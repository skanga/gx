package workspace

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"gx/internal/monitor"
)

// Monitors belongs to one terminal conversation. Shell jobs retain process
// ownership while this registry tracks undelivered events, including after exit.
type Monitors struct {
	Logs     monitor.LogDirectory
	mu       sync.Mutex
	active   []*watcher
	dirty    bool
	restart  monitor.Events
	starting int
}

func NewMonitors(storage, session string) *Monitors {
	m := &Monitors{Logs: monitor.NewLogDirectory(storage, session)}
	if note := m.Logs.RestartNote(); note != "" {
		m.restart.Hold(note, time.Now())
		_ = m.Logs.Save(nil)
	}
	return m
}

// SaveRecord retries failed writes on the next poll. It also runs immediately
// before an update relaunch, which can fall between two polls.
func (m *Monitors) SaveRecord() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.dirty {
		return nil
	}
	entries := make([]monitor.Entry, 0, len(m.active))
	for _, w := range m.active {
		entries = append(entries, monitor.Entry{Label: w.label, Command: w.command})
	}
	if err := m.Logs.Save(entries); err != nil {
		return err
	}
	m.dirty = false
	return nil
}

type watcher struct {
	process        *MonitorProcess
	label, command string
	mu             sync.Mutex
	log            monitor.OutputLog
	events         monitor.Events
	ended, removed bool
}

func (m *Monitors) Start(ctx context.Context, action *Action, label string) (string, error) {
	command := action.ShellCommand()
	if err := validateMonitorCommand(command); err != nil {
		return "", err
	}
	m.mu.Lock()
	if len(m.active)+m.starting >= 16 {
		m.mu.Unlock()
		return "", errors.New("monitor limit reached: 16 monitors run. Stop one first.")
	}
	m.starting++
	m.mu.Unlock()
	p, err := action.StartMonitor(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.starting--
	if err != nil {
		return "", err
	}
	if label == "" {
		label = command
	}
	m.active = append(m.active, &watcher{process: p, log: m.Logs.Output(p.ID()), command: command, label: monitor.CommandLabel(label)})
	m.dirty = true
	return p.ID(), nil
}

func (m *Monitors) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.active)
}

func (m *Monitors) List() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.active) == 0 {
		return "No monitors are running."
	}
	var out strings.Builder
	for _, w := range m.active {
		fmt.Fprintf(&out, "%s\t%s\t%s\n", w.process.ID(), w.label, w.command)
	}
	return out.String()
}

func (m *Monitors) snapshot() []*watcher {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.active)
}

// remove is called with the watcher's lock held, ordering stop and delivery.
func (m *Monitors) remove(w *watcher) {
	w.removed = true
	m.mu.Lock()
	defer m.mu.Unlock()
	if i := slices.Index(m.active, w); i >= 0 {
		m.active = slices.Delete(m.active, i, i+1)
		m.dirty = true
	}
}

func (m *Monitors) Stop(ctx context.Context, id string) (string, error) {
	for _, w := range m.snapshot() {
		if w.process.ID() != id {
			continue
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.removed {
			break
		}
		if err := w.process.Stop(ctx); err != nil {
			return "", err
		}
		m.remove(w)
		if err := w.log.Close(); err != nil {
			return "", err
		}
		return fmt.Sprintf("Monitor %s stopped.", id), nil
	}
	return "", fmt.Errorf("No monitor has id %s. Use action=list to see them.", id)
}

// Poll reads pending output and offers events to the session. A failed delivery
// stays queued. An ended watcher retires only after its final event is accepted.
func (m *Monitors) Poll(now time.Time, gap time.Duration, post func(string) error) error {
	var errs []error
	if err := m.SaveRecord(); err != nil {
		errs = append(errs, err)
	}
	if err := m.restart.Deliver("gx", "restart", "", now, post); err != nil {
		errs = append(errs, err)
	}
	for _, w := range m.snapshot() {
		w.mu.Lock()
		if !w.removed {
			if !w.ended {
				delta, result := w.process.Poll()
				if err := w.log.Append(delta); err != nil {
					errs = append(errs, err)
				}
				w.events.Observe(delta, result, now, gap)
				w.ended = result != nil
				if w.ended {
					if err := w.log.Close(); err != nil {
						errs = append(errs, err)
					}
				}
			}
			if err := w.events.Deliver(w.label, w.process.ID(), w.log.Path(), now, post); err != nil {
				errs = append(errs, err)
			} else if w.ended {
				m.remove(w)
			}
		}
		w.mu.Unlock()
	}
	return errors.Join(errs...)
}

// StopAll runs after foreground work has joined during a conversation switch.
func (m *Monitors) StopAll(ctx context.Context) error {
	var errs []error
	for _, w := range m.snapshot() {
		if _, err := m.Stop(ctx, w.process.ID()); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

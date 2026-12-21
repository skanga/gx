package runner

import (
	"bytes"
	"container/list"
	"encoding/json"
)

const maxBroughtRecords = 20000

type broughtRecord struct {
	name string
	file syncRecord
}

// The member order of the manifest's brought object is its eviction order.
// File timestamps belong to the checkout and do not record transfer order.
type broughtHistory struct {
	order  list.List
	byName map[string]*list.Element
}

func (h *broughtHistory) lookup(name string) syncRecord {
	if e := h.byName[name]; e != nil {
		return e.Value.(broughtRecord).file
	}
	return syncRecord{}
}

func (h *broughtHistory) store(name string, file syncRecord, refresh bool) {
	record := broughtRecord{name, file}
	if e := h.byName[name]; e != nil {
		e.Value = record
		if refresh {
			h.order.MoveToBack(e)
		}
	} else {
		if h.byName == nil {
			h.byName = make(map[string]*list.Element)
		}
		h.byName[name] = h.order.PushBack(record)
	}
}

func (h *broughtHistory) returned(name string, file syncRecord) {
	h.store(name, file, true)
	for h.order.Len() > maxBroughtRecords {
		oldest := h.order.Remove(h.order.Front()).(broughtRecord)
		delete(h.byName, oldest.name)
	}
}

// decodeGeneration has already validated the object and its file records.
func (h *broughtHistory) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return errBackManifest
	}
	*h = broughtHistory{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		name, ok := key.(string)
		if !ok {
			return errBackManifest
		}
		var file syncRecord
		if err := dec.Decode(&file); err != nil {
			return err
		}
		h.store(name, file, false)
	}
	_, err := dec.Token()
	return err
}

func (h *broughtHistory) MarshalJSON() ([]byte, error) {
	var out bytes.Buffer
	out.WriteByte('{')
	for e := h.order.Front(); e != nil; e = e.Next() {
		if e.Prev() != nil {
			out.WriteByte(',')
		}
		entry := e.Value.(broughtRecord)
		name, err := json.Marshal(entry.name)
		if err != nil {
			return nil, err
		}
		file, err := json.Marshal(entry.file)
		if err != nil {
			return nil, err
		}
		out.Write(name)
		out.WriteByte(':')
		out.Write(file)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

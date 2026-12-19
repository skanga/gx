package webfetch

import (
	"container/list"
	"sync"
	"time"
)

// Cache belongs to one agent. Its zero value is ready for use.
type Cache struct {
	mu                          sync.Mutex
	entries                     map[string]*list.Element
	recent                      list.List
	metadataBytes, contentBytes int
}

type entry struct {
	key     string
	value   converted
	expires time.Time
}

func (e entry) metadataBytes() int {
	return 32 + len(e.key) + len(e.value.url) + len(e.value.mimeType) + len(e.value.handle) + len(e.value.path)
}

func (c *Cache) remove(el *list.Element) {
	e := el.Value.(entry)
	c.metadataBytes -= e.metadataBytes()
	c.contentBytes -= len(e.value.content)
	delete(c.entries, e.key)
	c.recent.Remove(el)
}

func (c *Cache) lookup(key string, now time.Time) (converted, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.entries[key]; el != nil {
		e := el.Value.(entry)
		if now.Before(e.expires) {
			c.recent.MoveToFront(el)
			return e.value, true
		}
		c.remove(el)
	}
	return converted{}, false
}

func (c *Cache) store(key string, value converted, now time.Time) {
	const maxMetadata = 4 << 20
	const maxContent = 50 << 20
	e := entry{key: key, value: value, expires: now.Add(15 * time.Minute)}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.entries[key]; el != nil {
		c.remove(el)
	}
	for _, el := range c.entries {
		if !now.Before(el.Value.(entry).expires) {
			c.remove(el)
		}
	}
	if e.metadataBytes() > maxMetadata || len(value.content) > maxContent {
		return
	}
	if c.entries == nil {
		c.entries = make(map[string]*list.Element)
	}
	c.contentBytes += len(value.content)
	c.metadataBytes += e.metadataBytes()
	c.entries[key] = c.recent.PushFront(e)
	for len(c.entries) > 1024 || c.metadataBytes > maxMetadata || c.contentBytes > maxContent {
		c.remove(c.recent.Back())
	}
}

// A missing session file invalidates only the artifact that was checked.
func (c *Cache) dropArtifact(key, path string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.entries[key]; el != nil && el.Value.(entry).value.path == path {
		c.remove(el)
	}
}

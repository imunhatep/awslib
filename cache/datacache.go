package cache

import (
	"fmt"

	"github.com/imunhatep/awslib/metrics"
	"github.com/imunhatep/gocollection/slice"
	"github.com/rs/zerolog/log"
)

type HandlerInterface interface {
	Type() string
	Read(string, interface{}) bool
	Write(string, interface{}) error
}

type DataCache struct {
	namespace string
	handlers  []HandlerInterface
}

func NewDataCache() *DataCache {
	return &DataCache{}
}

func (c *DataCache) WithNamespace(namespace string) *DataCache {
	return &DataCache{
		handlers:  c.handlers,
		namespace: namespace,
	}
}

func (c *DataCache) WithHandlers(handlers ...HandlerInterface) *DataCache {
	return &DataCache{
		namespace: c.namespace,
		handlers:  append(c.handlers, handlers...),
	}
}

// Read decodes the entry stored under name into data and reports whether a handler
// had it. Metrics label the entry with the method part of name only (see keyMethod),
// so their series stay bounded by the methods called, not the parameters used.
func (c *DataCache) Read(name string, data interface{}) bool {
	cacheKey := c.getKey(name)
	log.Debug().Str("key", cacheKey).Msg("[DataCache.Read] read cache")
	method := keyMethod(name)

	for _, handler := range c.handlers {
		metrics.AwsResourceCacheRead.WithLabelValues(c.namespace, method, handler.Type()).Inc()
		if handler.Read(cacheKey, data) {
			metrics.AwsResourceCacheHit.WithLabelValues(c.namespace, method, handler.Type()).Inc()
			return true
		}
	}

	return false
}

func (c *DataCache) Write(name string, data interface{}) error {
	// A nil result carries nothing to store and gob refuses to encode it, so this
	// is not a cache write at all — leaving the write/error counters untouched.
	if IsNilValue(data) {
		log.Debug().Str("key", c.getKey(name)).Msg("[DataCache.Write] nil value, nothing to cache")
		return nil
	}

	var errors []error

	cacheKey := c.getKey(name)
	log.Debug().Str("key", cacheKey).Msg("[DataCache.Write] write cache")
	method := keyMethod(name)

	for _, handler := range c.handlers {
		metrics.AwsResourceCacheWrite.WithLabelValues(c.namespace, method, handler.Type()).Inc()

		if err := handler.Write(cacheKey, data); err != nil {
			errors = append(errors, err)
			metrics.AwsResourceCacheError.WithLabelValues(c.namespace, method, handler.Type()).Inc()
		}
	}

	return slice.Head(errors).OrEmpty()
}

func (c *DataCache) getKey(name string) string {
	return fmt.Sprintf("%s:%s", c.namespace, name)
}

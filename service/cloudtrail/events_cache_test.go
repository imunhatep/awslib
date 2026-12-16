package cloudtrail

import (
	"bytes"
	"context"
	"encoding/gob"
	"strings"
	"testing"
	"time"

	"github.com/imunhatep/awslib/cache"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gobHandler stores gob-encoded entries and records every key it is asked for.
type gobHandler struct {
	entries map[string][]byte
	keys    []string
}

func (h *gobHandler) Type() string { return "gob" }

func (h *gobHandler) Read(key string, data interface{}) bool {
	h.keys = append(h.keys, key)

	entry, ok := h.entries[key]
	if !ok {
		return false
	}

	return gob.NewDecoder(bytes.NewReader(entry)).Decode(data) == nil
}

func (h *gobHandler) Write(key string, data interface{}) error {
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(data); err != nil {
		return err
	}

	h.entries[key] = buf.Bytes()

	return nil
}

// Every lookup shares one namespace and is told apart by its key, so the cache
// metrics, labelled by namespace and key method, do not grow per lookup. A repeated
// lookup is still served from the cache.
func TestListEventsByLookupCachedKeysOnLookupInOneNamespace(t *testing.T) {
	api := &fakeLookup{pages: 1}
	repo := newTestRepository(context.Background(), api)
	handler := &gobHandler{entries: map[string][]byte{}}
	dc := cache.NewDataCache().WithHandlers(handler)

	end := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	first := NewLookupMiddleware().WithStartTime(end.Add(-time.Hour)).WithEndTime(end)
	second := NewLookupMiddleware().WithStartTime(end.Add(-2 * time.Hour)).WithEndTime(end)

	events, err := repo.ListEventsByLookupCached(dc, first)
	require.NoError(t, err)
	require.Len(t, events, testPageSize)

	_, err = repo.ListEventsByLookupCached(dc, second)
	require.NoError(t, err)
	require.Equal(t, 2, api.callCount())

	cached, err := repo.ListEventsByLookupCached(dc, first)
	require.NoError(t, err)
	assert.Len(t, cached, testPageSize)
	assert.Equal(t, 2, api.callCount(), "a repeated lookup is read from the cache")

	require.Len(t, handler.keys, 3)
	assert.NotEqual(t, handler.keys[0], handler.keys[1], "different lookups use different keys")
	assert.Equal(t, handler.keys[0], handler.keys[2])

	for _, key := range handler.keys {
		ns, _, found := strings.Cut(key, ":cloudtrail:")
		assert.True(t, found, key)
		assert.NotContains(t, ns, first.Hash())
		assert.NotContains(t, ns, second.Hash())
	}
}

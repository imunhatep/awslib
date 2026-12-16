package cache

import (
	"testing"

	"github.com/imunhatep/awslib/metrics"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mapHandler keeps entries in a map. Read reports a hit without decoding, which is
// all the metrics need.
type mapHandler struct {
	entries map[string]any
}

func (h *mapHandler) Type() string { return "map" }

func (h *mapHandler) Read(key string, _ interface{}) bool {
	_, ok := h.entries[key]
	return ok
}

func (h *mapHandler) Write(key string, data interface{}) error {
	h.entries[key] = data
	return nil
}

func TestKeyMethodStripsTheParameterHash(t *testing.T) {
	assert.Equal(t, "ListInstancesByInput", keyMethod(Key("ListInstancesByInput", "a", 1)))
	assert.Equal(t, "AWS::CloudTrail::Event", keyMethod(Key("AWS::CloudTrail::Event", "x")))

	for _, name := range []string{
		"ListInstancesAll",     // Key without parameters
		"AWS::EC2::Instance",   // a name not built by Key
		"Get-0123456789abcdeZ", // not hex
		"Get-0123456789ABCDEF", // Key writes lower case only
		"Get_0123456789abcdef", // no dash
		"-0123456789abcdef",    // nothing before the hash
		"",
	} {
		assert.Equal(t, name, keyMethod(name), name)
	}
}

// Cache metrics are labelled by method, so calls with different parameters share
// one series instead of adding one each.
func TestDataCacheMetricsLabelByMethod(t *testing.T) {
	const ns = "100000000099:eu-central-1:test"
	dc := NewDataCache().WithHandlers(&mapHandler{entries: map[string]any{}}).WithNamespace(ns)

	for i := range 3 {
		key := Key("ListThings", i)
		require.NoError(t, dc.Write(key, []int{i}))
		require.True(t, dc.Read(key, &[]int{}))
	}

	assert.Equal(t, 3.0, counterValue(t, metrics.AwsResourceCacheWrite.WithLabelValues(ns, "ListThings", "map")))
	assert.Equal(t, 3.0, counterValue(t, metrics.AwsResourceCacheRead.WithLabelValues(ns, "ListThings", "map")))
	assert.Equal(t, 3.0, counterValue(t, metrics.AwsResourceCacheHit.WithLabelValues(ns, "ListThings", "map")))
}

func counterValue(t *testing.T, counter prometheus.Counter) float64 {
	t.Helper()

	var m dto.Metric
	require.NoError(t, counter.Write(&m))

	return m.GetCounter().GetValue()
}

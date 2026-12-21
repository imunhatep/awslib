package metrics

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testLabels = prometheus.Labels{"account_id": "111", "region": "eu-central-1", "resource_type": "test", "method": "Test"}

// gather registers the metrics with a fresh registry under subsystem and returns the
// exported families by name.
func gather(t *testing.T, subsystem string) map[string]float64 {
	t.Helper()

	// registerMetrics sets the package-wide flag; later tests must see it unset
	enabled := AwsMetricsEnabled
	t.Cleanup(func() { AwsMetricsEnabled = enabled })

	registry := prometheus.NewRegistry()
	registerMetrics(registry, subsystem)

	families, err := registry.Gather()
	require.NoError(t, err)

	values := map[string]float64{}
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			if metric.GetCounter() != nil {
				values[family.GetName()] += metric.GetCounter().GetValue()
			}
		}
	}

	return values
}

// Every metric exists before InitMetrics, so code records without checking first.
func TestMetricsAreUsableBeforeRegistration(t *testing.T) {
	for _, collector := range collectors() {
		assert.NotNil(t, collector)
	}

	assert.NotPanics(t, func() {
		AwsApiRequests.With(testLabels).Inc()
		AwsRepoCallDuration.With(testLabels).Observe(1)
		AwsRateLimitRPS.With(prometheus.Labels{"account_id": "111", "region": "eu-central-1", "aws_service": "EC2", "bucket": "*"}).Set(5)
	})
}

// Registration prefixes every name with the subsystem, so the names stay what they
// were when the subsystem went into each metric's options, and values recorded
// before registration are exported.
func TestRegistrationPrefixesNamesAndKeepsEarlierValues(t *testing.T) {
	AwsApiRequests.With(testLabels).Inc()

	values := gather(t, "cloudevo_aws")

	assert.GreaterOrEqual(t, values["cloudevo_aws_api_request_count"], 1.0)
	for name := range values {
		assert.True(t, strings.HasPrefix(name, "cloudevo_aws_"), name)
	}
}

func TestRegistrationWithoutSubsystemKeepsBareNames(t *testing.T) {
	AwsApiRequests.With(testLabels).Inc()

	assert.Contains(t, gather(t, ""), "api_request_count")
}

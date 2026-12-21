package ratelimit

import (
	"context"
	"testing"

	awsmiddleware "github.com/aws/aws-sdk-go-v2/aws/middleware"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/middleware"
	"github.com/imunhatep/awslib/metrics"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Metrics are recorded without InitMetrics, so these tests read them unregistered.
// Each test uses its own account ID, so the series of one test never collect the
// requests of another.

// value reads a counter or gauge.
func value(t *testing.T, metric prometheus.Metric) float64 {
	t.Helper()

	var m dto.Metric
	require.NoError(t, metric.Write(&m))

	if m.Counter != nil {
		return m.Counter.GetValue()
	}

	return m.Gauge.GetValue()
}

func requests(t *testing.T, account, region, service, bucket string) float64 {
	return value(t, metrics.AwsRateLimitRequests.With(bucketLabels(account, region, service, bucket)))
}

// Every request attempt is counted against each bucket it took a token from, so the
// rate of the counter is the current request rate of that bucket.
func TestWaitCountsRequestsPerBucket(t *testing.T) {
	limiter := testLimiter(t, Service{
		Shared:     &Limit{RPS: 1000, Burst: 1000},
		Operations: map[string]Limit{"DescribeA": {RPS: 1000, Burst: 1000}},
	})
	ctx := context.Background()

	for range 3 {
		require.NoError(t, limiter.Wait(ctx, "100000000001", "eu-central-1", "Test", "DescribeA"))
	}
	require.NoError(t, limiter.Wait(ctx, "100000000001", "eu-central-1", "Test", "DescribeB"))

	assert.Equal(t, 4.0, requests(t, "100000000001", "eu-central-1", "Test", "*"), "the shared bucket sees every operation")
	assert.Equal(t, 3.0, requests(t, "100000000001", "eu-central-1", "Test", "DescribeA"))
	assert.Equal(t, 0.0, requests(t, "100000000001", "eu-central-1", "Test", "DescribeB"), "only the shared bucket limits DescribeB")
}

// A bucket publishes what it allows and the documented quota behind it, under the
// same labels as its request count.
func TestBucketPublishesItsLimits(t *testing.T) {
	limiter := testLimiter(t, Service{Read: Limit{RPS: 20, Burst: 40}})

	require.NoError(t, limiter.Wait(context.Background(), "100000000002", "eu-central-1", "Test", "GetThing"))

	labels := bucketLabels("100000000002", "eu-central-1", "Test", "GetThing")
	assert.Equal(t, 10.0, value(t, metrics.AwsRateLimitRPS.With(labels)), "quota times the share")
	assert.Equal(t, 20.0, value(t, metrics.AwsRateLimitBurst.With(labels)))
	assert.Equal(t, 20.0, value(t, metrics.AwsRateLimitQuotaRPS.With(labels)))
}

// A global service has one bucket per account, reported under region "global".
func TestGlobalBucketReportsGlobalRegion(t *testing.T) {
	limiter := testLimiter(t, Service{Scope: Global, Read: Limit{RPS: 1000, Burst: 1000}})
	ctx := context.Background()

	require.NoError(t, limiter.Wait(ctx, "100000000003", "eu-central-1", "Test", "ListUsers"))
	require.NoError(t, limiter.Wait(ctx, "100000000003", "us-east-1", "Test", "ListUsers"))

	assert.Equal(t, 2.0, requests(t, "100000000003", "global", "Test", "ListUsers"))
	assert.Equal(t, 1000.0, value(t, metrics.AwsRateLimitQuotaRPS.With(bucketLabels("100000000003", "global", "Test", "ListUsers"))))
}

func TestIsThrottle(t *testing.T) {
	assert.True(t, isThrottle(&smithy.GenericAPIError{Code: "ThrottlingException"}))
	assert.True(t, isThrottle(&smithy.GenericAPIError{Code: "RequestLimitExceeded"}))
	assert.False(t, isThrottle(&smithy.GenericAPIError{Code: "AccessDeniedException"}))
}

// The middleware counts every attempt AWS rejected as throttled, and nothing else.
func TestMiddlewareCountsThrottledAttempts(t *testing.T) {
	limiter := testLimiter(t, Service{Read: Limit{RPS: 1000, Burst: 1000}})

	stack := middleware.NewStack("test", func() interface{} { return struct{}{} })
	require.NoError(t, Middleware(
		func() *Limiter { return limiter },
		func() string { return "100000000004" },
		func() string { return "eu-central-1" },
	)(stack))

	send := func(err error) {
		ctx := awsmiddleware.SetServiceID(context.Background(), "Test")
		ctx = awsmiddleware.SetOperationName(ctx, "GetThing")

		_, _, got := stack.HandleMiddleware(ctx, struct{}{}, middleware.HandlerFunc(
			func(context.Context, interface{}) (interface{}, middleware.Metadata, error) {
				return nil, middleware.Metadata{}, err
			},
		))
		assert.Equal(t, err, got, "the middleware returns the attempt's error unchanged")
	}

	send(&smithy.GenericAPIError{Code: "ThrottlingException"})
	send(&smithy.GenericAPIError{Code: "Throttling"})
	send(&smithy.GenericAPIError{Code: "AccessDeniedException"})
	send(nil)

	throttled := metrics.AwsApiThrottled.With(map[string]string{
		"account_id": "100000000004", "region": "eu-central-1", "aws_service": "Test", "operation": "GetThing",
	})
	assert.Equal(t, 2.0, value(t, throttled))
	assert.Equal(t, 4.0, requests(t, "100000000004", "eu-central-1", "Test", "GetThing"), "every attempt took a token")
}

// A throttle of a global service is counted under region "global", like its buckets,
// so the two join by account, region and service.
func TestMiddlewareCountsGlobalThrottleUnderGlobalRegion(t *testing.T) {
	limiter := testLimiter(t, Service{Scope: Global, Read: Limit{RPS: 1000, Burst: 1000}})

	stack := middleware.NewStack("test", func() interface{} { return struct{}{} })
	require.NoError(t, Middleware(
		func() *Limiter { return limiter },
		func() string { return "100000000005" },
		func() string { return "us-east-1" },
	)(stack))

	ctx := awsmiddleware.SetServiceID(context.Background(), "Test")
	ctx = awsmiddleware.SetOperationName(ctx, "ListUsers")
	_, _, _ = stack.HandleMiddleware(ctx, struct{}{}, middleware.HandlerFunc(
		func(context.Context, interface{}) (interface{}, middleware.Metadata, error) {
			return nil, middleware.Metadata{}, &smithy.GenericAPIError{Code: "Throttling"}
		},
	))

	throttled := func(region string) float64 {
		return value(t, metrics.AwsApiThrottled.With(map[string]string{
			"account_id": "100000000005", "region": region, "aws_service": "Test", "operation": "ListUsers",
		}))
	}
	assert.Equal(t, 1.0, throttled("global"))
	assert.Equal(t, 0.0, throttled("us-east-1"))
	assert.Equal(t, 1.0, requests(t, "100000000005", "global", "Test", "ListUsers"))
}

// Without a limiter there are no buckets to join, and the client's region is kept.
func TestBucketRegionOfNilLimiterKeepsRegion(t *testing.T) {
	var limiter *Limiter
	assert.Equal(t, "us-east-1", limiter.bucketRegion("us-east-1", "IAM", "ListUsers"))
}

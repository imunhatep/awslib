package v3

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/emrserverless"
	"github.com/imunhatep/awslib/ratelimit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// emrServerlessStub answers GetJobRun, throttling the first throttled requests with
// the 429 EMR Serverless returns, then succeeding.
func emrServerlessStub(t *testing.T, throttled int32) (*httptest.Server, *atomic.Int32) {
	t.Helper()

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		w.Header().Set("Content-Type", "application/json")

		if n <= throttled {
			w.Header().Set("X-Amzn-ErrorType", "TooManyRequestsException")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"message":"Too Many Requests"}`))

			return
		}

		_, _ = w.Write([]byte(`{"jobRun":{"applicationId":"app","jobRunId":"run","arn":"arn:aws:emr-serverless:eu-central-1:111111111111:/applications/app/jobruns/run","state":"SUCCESS"}}`))
	}))
	t.Cleanup(server.Close)

	return server, &requests
}

func stubClient(server *httptest.Server, limiter *ratelimit.Limiter) *Client {
	client := newClientFromConfig(aws.Config{
		Region:       "eu-central-1",
		Credentials:  credentials.NewStaticCredentialsProvider("AKID", "SECRET", ""),
		BaseEndpoint: aws.String(server.URL),
		Retryer:      NewRetryer,
	}, "111111111111")

	return client.WithRateLimiter(limiter)
}

// GetJobRun at 2 rps documented and a share of 1, burst 1: every request after the
// first waits 500ms. This is the call that starved the EMR Serverless quota.
func testEmrLimiter(t *testing.T) *ratelimit.Limiter {
	t.Helper()

	limiter, err := ratelimit.New(ratelimit.Config{
		Share: 1,
		Limits: ratelimit.Table{emrserverless.ServiceID: {
			Operations: map[string]ratelimit.Limit{"GetJobRun": {RPS: 2, Burst: 1}},
		}},
	})
	require.NoError(t, err)

	return limiter
}

func getJobRun(t *testing.T, client *Client) {
	t.Helper()

	svc := emrserverless.NewFromConfig(client.Config())
	_, err := svc.GetJobRun(context.Background(), &emrserverless.GetJobRunInput{
		ApplicationId: aws.String("app"),
		JobRunId:      aws.String("run"),
	})
	require.NoError(t, err)
}

func TestConfigRateLimitsServiceClients(t *testing.T) {
	server, requests := emrServerlessStub(t, 0)
	client := stubClient(server, testEmrLimiter(t))

	start := time.Now()
	for range 3 {
		getJobRun(t, client)
	}

	assert.Equal(t, int32(3), requests.Load())
	assert.GreaterOrEqual(t, time.Since(start), 950*time.Millisecond, "3 calls at 2 rps, burst 1")
}

// A retry draws from the same quota as the request it repeats, so each attempt
// waits, not only the first.
func TestConfigRateLimitsEveryRetryAttempt(t *testing.T) {
	server, requests := emrServerlessStub(t, 1)
	client := stubClient(server, testEmrLimiter(t))

	start := time.Now()
	getJobRun(t, client)

	assert.Equal(t, int32(2), requests.Load(), "one throttled attempt, one retry")
	assert.GreaterOrEqual(t, time.Since(start), 450*time.Millisecond, "the retry waited for a token")
}

func TestWithRateLimiterNilDisablesLimiting(t *testing.T) {
	server, requests := emrServerlessStub(t, 0)
	client := stubClient(server, nil)

	start := time.Now()
	for range 5 {
		getJobRun(t, client)
	}

	assert.Equal(t, int32(5), requests.Load())
	assert.Less(t, time.Since(start), 500*time.Millisecond)
}

func TestConfigUsesProcessDefaultLimiter(t *testing.T) {
	original := ratelimit.Default()
	t.Cleanup(func() { ratelimit.SetDefault(original) })
	ratelimit.SetDefault(testEmrLimiter(t))

	server, _ := emrServerlessStub(t, 0)
	client := newClientFromConfig(aws.Config{
		Region:       "eu-central-1",
		Credentials:  credentials.NewStaticCredentialsProvider("AKID", "SECRET", ""),
		BaseEndpoint: aws.String(server.URL),
	}, "111111111111")

	start := time.Now()
	getJobRun(t, client)
	getJobRun(t, client)

	assert.GreaterOrEqual(t, time.Since(start), 450*time.Millisecond)
}

// Config hands out a copy: installing the limiter must not grow the base config's
// option list, which every region client of the account shares.
func TestConfigDoesNotMutateTheBaseConfig(t *testing.T) {
	base := aws.Config{Region: "eu-central-1"}
	client := newClientFromConfig(base, "111111111111")

	first := client.Config()
	second := client.Config()

	assert.Len(t, first.APIOptions, 1)
	assert.Len(t, second.APIOptions, 1)
	assert.Empty(t, client.GetConfig().APIOptions)
}

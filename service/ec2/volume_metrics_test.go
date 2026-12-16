package ec2

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	cfg "github.com/aws/aws-sdk-go-v2/service/configservice/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/imunhatep/awslib/metrics"
	ptypes "github.com/imunhatep/awslib/provider/types"
	v3 "github.com/imunhatep/awslib/provider/v3"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newActionStub answers every EC2 action with an empty success response.
func newActionStub(t *testing.T, account ptypes.AwsAccountID) *Ec2Repository {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())

		w.Header().Set("Content-Type", "text/xml")
		_, _ = fmt.Fprintf(w, `<%[1]sResponse xmlns="%[2]s"><requestId>r</requestId><return>true</return></%[1]sResponse>`,
			r.PostForm.Get("Action"), ec2NS)
	}))
	t.Cleanup(srv.Close)

	client, err := v3.NewClientForAccount(context.Background(), account,
		config.WithRegion("eu-west-1"),
		config.WithBaseEndpoint(srv.URL),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("AKIATEST", "secret", "")),
		config.WithRetryMaxAttempts(1),
	)
	require.NoError(t, err)

	return NewEc2Repository(context.Background(), client)
}

func metricValue(t *testing.T, metric prometheus.Metric) float64 {
	t.Helper()

	var m dto.Metric
	require.NoError(t, metric.Write(&m))

	if m.Counter != nil {
		return m.Counter.GetValue()
	}

	return m.Gauge.GetValue()
}

// Volume writes are counted as requests under the AWS API call they make, so they
// line up with their errors, and are not reported as fetched resources.
func TestVolumeWritesCountRequestsByApiCall(t *testing.T) {
	const account = "100000000101"
	repo := newActionStub(t, account)

	_, err := repo.DeleteVolume(&ec2.DeleteVolumeInput{VolumeId: aws.String("vol-1")})
	require.NoError(t, err)

	_, err = repo.DeleteVolumeTags(&ec2.DeleteTagsInput{
		Resources: []string{"vol-1"},
		Tags:      []types.Tag{{Key: aws.String("k")}},
	})
	require.NoError(t, err)

	labels := func(method string) prometheus.Labels {
		return repo.promLabels(method, cfg.ResourceTypeVolume)
	}

	assert.Equal(t, 1.0, metricValue(t, metrics.AwsApiRequests.With(labels("DeleteVolume"))))
	assert.Equal(t, 0.0, metricValue(t, metrics.AwsApiResourcesFetched.With(labels("DeleteVolume"))))
	assert.Equal(t, 1.0, metricValue(t, metrics.AwsApiRequests.With(labels("DeleteTags"))))
	assert.Equal(t, 0.0, metricValue(t, metrics.AwsApiRequests.With(labels("DeleteVolumeTags"))))
}

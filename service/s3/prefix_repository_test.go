package s3

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	v3 "github.com/imunhatep/awslib/provider/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeObjects serves objects objects of size bytes each, pageSize per page. With wrongRegion set,
// requests not carrying that region answer the way S3 answers a request to the wrong endpoint.
type fakeObjects struct {
	objects, pageSize int
	size              int64
	wrongRegion       string

	calls   int
	regions []string
}

func (f *fakeObjects) ListObjectsV2(_ context.Context, in *awss3.ListObjectsV2Input, optFns ...func(*awss3.Options)) (*awss3.ListObjectsV2Output, error) {
	f.calls++

	opts := awss3.Options{}
	for _, fn := range optFns {
		fn(&opts)
	}
	f.regions = append(f.regions, opts.Region)

	if f.wrongRegion != "" && opts.Region != f.wrongRegion {
		resp := &http.Response{StatusCode: http.StatusMovedPermanently, Header: http.Header{}}
		resp.Header.Set("X-Amz-Bucket-Region", f.wrongRegion)

		return nil, &smithyhttp.ResponseError{Response: &smithyhttp.Response{Response: resp}, Err: assert.AnError}
	}

	offset := 0
	if in.ContinuationToken != nil {
		offset, _ = strconv.Atoi(*in.ContinuationToken)
	}

	end := min(offset+f.pageSize, f.objects)
	out := &awss3.ListObjectsV2Output{IsTruncated: aws.Bool(end < f.objects)}

	for i := offset; i < end; i++ {
		out.Contents = append(out.Contents, types.Object{Key: aws.String(aws.ToString(in.Prefix) + strconv.Itoa(i)), Size: aws.Int64(f.size)})
	}

	if end < f.objects {
		out.NextContinuationToken = aws.String(strconv.Itoa(end))
	}

	return out, nil
}

func prefixRepo(api listObjectsAPI) *S3Repository {
	return &S3Repository{ctx: context.Background(), client: &v3.Client{}, objectsClient: api}
}

func TestFetchPrefixUsageSumsEveryPage(t *testing.T) {
	api := &fakeObjects{objects: 2500, pageSize: 1000, size: 10}

	usage, err := prefixRepo(api).FetchPrefixUsage("logs", "logs/2026/08/14/09/", 0)
	require.NoError(t, err)

	assert.Equal(t, PrefixUsage{Bucket: "logs", Prefix: "logs/2026/08/14/09/", Objects: 2500, Bytes: 25000, Complete: true}, usage)
	assert.Equal(t, 3, api.calls)
}

func TestFetchPrefixUsageStopsAboveTheLimit(t *testing.T) {
	api := &fakeObjects{objects: 5000, pageSize: 1000, size: 10}

	usage, err := prefixRepo(api).FetchPrefixUsage("logs", "p/", 15000)
	require.NoError(t, err)

	assert.False(t, usage.Complete, "a partial sum is a lower bound")
	assert.Equal(t, int64(20000), usage.Bytes)
	assert.Equal(t, 2, api.calls, "listing stops once the limit is exceeded")
}

func TestFetchPrefixUsageEmptyPrefix(t *testing.T) {
	usage, err := prefixRepo(&fakeObjects{pageSize: 1000}).FetchPrefixUsage("logs", "none/", 100)
	require.NoError(t, err)

	assert.True(t, usage.Complete)
	assert.Zero(t, usage.Bytes)
}

func TestFetchPrefixUsageFollowsARegionRedirectOnce(t *testing.T) {
	api := &fakeObjects{objects: 3, pageSize: 1000, size: 1, wrongRegion: "eu-west-1"}

	usage, err := prefixRepo(api).FetchPrefixUsage("logs", "p/", 0)
	require.NoError(t, err)

	assert.Equal(t, int64(3), usage.Bytes)
	assert.Equal(t, []string{"", "eu-west-1"}, api.regions)
}

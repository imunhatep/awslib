package s3

import (
	"context"
	"net/http"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	cfg "github.com/aws/aws-sdk-go-v2/service/configservice/types"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/go-errors/errors"
	"github.com/imunhatep/awslib/metrics"
)

// listObjectsAPI is the part of the SDK client FetchPrefixUsage needs; tests substitute it.
type listObjectsAPI interface {
	ListObjectsV2(context.Context, *awss3.ListObjectsV2Input, ...func(*awss3.Options)) (*awss3.ListObjectsV2Output, error)
}

// PrefixUsage is how much data lies under one S3 prefix.
type PrefixUsage struct {
	Bucket  string
	Prefix  string
	Objects int64
	Bytes   int64

	// Complete is false when the listing stopped early, at the caller's byte limit: Bytes is then
	// a lower bound.
	Complete bool
}

// FetchPrefixUsage sums the size of every object under prefix in bucket, one ListObjectsV2 page
// (1,000 objects) at a time. With stopAbove > 0 it stops as soon as the sum exceeds stopAbove and
// returns Complete=false: a caller checking a budget needs to know the budget is blown, not by how
// much, and a large prefix is thousands of pages.
//
// A bucket in another region than the client's is followed once, to the region S3 names in its
// redirect. Not cached (the name keeps it out of generate-cached): objects keep arriving under a
// prefix that is being written.
func (r *S3Repository) FetchPrefixUsage(bucket, prefix string, stopAbove int64) (PrefixUsage, error) {
	usage := PrefixUsage{Bucket: bucket, Prefix: prefix}

	var api listObjectsAPI = r.s3Client()
	if r.objectsClient != nil {
		api = r.objectsClient
	}

	var opts []func(*awss3.Options)
	var token *string
	redirected := false

	for {
		if metrics.AwsMetricsEnabled {
			metrics.AwsApiRequests.With(r.promLabels("ListObjectsV2", cfg.ResourceTypeBucket)).Inc()
		}

		out, err := api.ListObjectsV2(r.ctx, &awss3.ListObjectsV2Input{
			Bucket:            aws.String(bucket),
			Prefix:            aws.String(prefix),
			ContinuationToken: token,
		}, opts...)
		if err != nil {
			if metrics.AwsMetricsEnabled {
				metrics.AwsApiRequestErrors.With(r.promLabels("ListObjectsV2", cfg.ResourceTypeBucket)).Inc()
			}

			if region := redirectRegion(err); region != "" && !redirected && token == nil {
				redirected = true
				opts = []func(*awss3.Options){func(o *awss3.Options) { o.Region = region }}

				continue
			}

			return usage, errors.New(err)
		}

		for _, obj := range out.Contents {
			usage.Objects++
			usage.Bytes += aws.ToInt64(obj.Size)
		}

		if stopAbove > 0 && usage.Bytes > stopAbove {
			return usage, nil
		}

		next := aws.ToString(out.NextContinuationToken)
		if !aws.ToBool(out.IsTruncated) || next == "" {
			usage.Complete = true
			return usage, nil
		}

		if token != nil && *token == next {
			return usage, errors.Errorf("ListObjectsV2 returned the same continuation token twice for s3://%s/%s", bucket, prefix)
		}

		token = aws.String(next)
	}
}

// redirectRegion returns the region S3 names when a request reached the wrong regional endpoint
// (301 PermanentRedirect, or a 400 whose signature names the wrong region), or "" for any other
// error.
func redirectRegion(err error) string {
	var re *smithyhttp.ResponseError
	if !errors.As(err, &re) || re.Response == nil {
		return ""
	}

	switch re.Response.StatusCode {
	case http.StatusMovedPermanently, http.StatusBadRequest:
		return strings.TrimSpace(re.Response.Header.Get("X-Amz-Bucket-Region"))
	}

	return ""
}

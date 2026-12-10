package rds

import (
	"strconv"

	"github.com/Masterminds/semver"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsrds "github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/rds/types"
	"github.com/go-errors/errors"
	"github.com/imunhatep/awslib/metrics"
	ccfg "github.com/imunhatep/awslib/service/cfg"
	"github.com/rs/zerolog/log"
)

type DbEngineName string

func (r *RdsRepository) FindMinimalDBEngineVersions(engine DbEngineName) (types.DBEngineVersion, error) {
	query := &awsrds.DescribeDBEngineVersionsInput{Engine: aws.String(string(engine))}
	versions, err := r.ListDBEngineVersionsByInput(query)
	if err != nil {
		return types.DBEngineVersion{}, errors.New(err)
	}

	minVer := minimalStandardEngineVersion(versions)

	return minVer, nil
}

func (r *RdsRepository) ListDBEngineVersionsByInput(query *awsrds.DescribeDBEngineVersionsInput) ([]types.DBEngineVersion, error) {
	var versions []types.DBEngineVersion

	p := awsrds.NewDescribeDBEngineVersionsPaginator(r.rdsClient(), query)
	for p.HasMorePages() {
		if metrics.AwsMetricsEnabled {
			metrics.AwsApiRequests.With(r.promLabels("DescribeDBEngineVersions", ccfg.ResourceTypeDBEngineVersion)).Inc()
		}

		resp, err := p.NextPage(r.ctx)
		if err != nil {
			if metrics.AwsMetricsEnabled {
				metrics.AwsApiRequestErrors.With(r.promLabels("DescribeDBEngineVersions", ccfg.ResourceTypeDBEngineVersion)).Inc()
			}

			return versions, errors.New(err)
		}

		versions = append(versions, resp.DBEngineVersions...)
	}

	if metrics.AwsMetricsEnabled {
		metrics.AwsApiResourcesFetched.
			With(r.promLabels("ListDBEngineVersions", ccfg.ResourceTypeDBEngineVersion)).
			Add(float64(len(versions)))
	}

	return versions, nil
}

// minimalStandardEngineVersion returns the lowest engine version still in standard
// support, or an empty DBEngineVersion when there is none.
//
// RDS lists Extended Support (paid) versions with an "-rds.<date>" suffix, which semver
// reads as a prerelease. A major version that has any such version is in Extended
// Support, so every version of that major is skipped; the minimum is the lowest version
// of the remaining majors.
//
// The result does not depend on the order AWS lists versions in: the first pass finds
// the Extended Support majors, the second takes the lowest of the rest.
func minimalStandardEngineVersion(versions []types.DBEngineVersion) types.DBEngineVersion {
	type parsed struct {
		raw     types.DBEngineVersion
		version *semver.Version
		major   string
	}

	candidates := make([]parsed, 0, len(versions))
	extendedSupport := map[string]bool{}

	for _, v := range versions {
		ver, err := semver.NewVersion(aws.ToString(v.EngineVersion))
		if err != nil {
			log.Error().Err(err).
				Str("version", aws.ToString(v.EngineVersion)).
				Msg("[RdsRepository.FindMinimalDBEngineVersions] failed to parse version")

			continue
		}

		major := engineMajorVersion(v, ver)
		if ver.Prerelease() != "" {
			extendedSupport[major] = true
			continue
		}

		candidates = append(candidates, parsed{raw: v, version: ver, major: major})
	}

	var minimal *parsed
	for i := range candidates {
		c := &candidates[i]
		if extendedSupport[c.major] {
			continue
		}

		if minimal == nil || c.version.LessThan(minimal.version) {
			minimal = c
		}
	}

	if minimal == nil {
		return types.DBEngineVersion{}
	}

	log.Trace().
		Str("version", aws.ToString(minimal.raw.EngineVersion)).
		Int("extendedSupportMajors", len(extendedSupport)).
		Msg("[RdsRepository.FindMinimalDBEngineVersions] minimal standard-support version")

	return minimal.raw
}

// engineMajorVersion is the major version as RDS defines it ("8.0" and "8.4" for MySQL,
// "16" for PostgreSQL). Older responses may lack MajorEngineVersion; the semver major is
// the fallback, which is exact for PostgreSQL but merges MySQL 8.0 with 8.4.
func engineMajorVersion(v types.DBEngineVersion, ver *semver.Version) string {
	if major := aws.ToString(v.MajorEngineVersion); major != "" {
		return major
	}

	return strconv.FormatInt(ver.Major(), 10)
}

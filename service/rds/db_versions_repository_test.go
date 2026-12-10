package rds

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds/types"
	"github.com/stretchr/testify/assert"
)

func engineVersion(version, major string) types.DBEngineVersion {
	v := types.DBEngineVersion{EngineVersion: aws.String(version)}
	if major != "" {
		v.MajorEngineVersion = aws.String(major)
	}

	return v
}

func versionsOf(in ...types.DBEngineVersion) []string {
	return []string{aws.ToString(minimalStandardEngineVersion(in).EngineVersion)}
}

func TestMinimalStandardEngineVersion(t *testing.T) {
	tests := []struct {
		name     string
		versions []types.DBEngineVersion
		want     string
	}{
		{
			name:     "ascending",
			versions: []types.DBEngineVersion{engineVersion("13.7", "13"), engineVersion("14.10", "14"), engineVersion("16.4", "16")},
			want:     "13.7",
		},
		{
			// the old fold compared a version with itself and returned whatever came first
			name:     "lowest is not listed first",
			versions: []types.DBEngineVersion{engineVersion("16.4", "16"), engineVersion("14.10", "14"), engineVersion("13.7", "13")},
			want:     "13.7",
		},
		{
			name: "extended support major is skipped entirely",
			versions: []types.DBEngineVersion{
				engineVersion("11.22", "11"), engineVersion("11.22-rds.20240418", "11"),
				engineVersion("12.19", "12"), engineVersion("13.7", "13"),
			},
			want: "12.19",
		},
		{
			name: "extended support listed after higher majors",
			versions: []types.DBEngineVersion{
				engineVersion("13.7", "13"), engineVersion("12.19", "12"),
				engineVersion("11.22", "11"), engineVersion("11.22-rds.20240418", "11"),
			},
			want: "12.19",
		},
		{
			// MySQL 8.0 in Extended Support must not take 8.4 down with it
			name: "mysql 8.0 extended support keeps 8.4",
			versions: []types.DBEngineVersion{
				engineVersion("8.0.40", "8.0"), engineVersion("8.0.40-rds.20250101", "8.0"),
				engineVersion("8.4.3", "8.4"), engineVersion("9.1.0", "9.1"),
			},
			want: "8.4.3",
		},
		{
			name: "no MajorEngineVersion falls back to the semver major",
			versions: []types.DBEngineVersion{
				engineVersion("12.19", ""), engineVersion("11.22-rds.20240418", ""), engineVersion("11.22", ""),
			},
			want: "12.19",
		},
		{
			name:     "unparseable versions are ignored",
			versions: []types.DBEngineVersion{engineVersion("not-a-version", "x"), engineVersion("14.10", "14")},
			want:     "14.10",
		},
		{
			name:     "every major in extended support",
			versions: []types.DBEngineVersion{engineVersion("11.22", "11"), engineVersion("11.22-rds.20240418", "11")},
			want:     "",
		},
		{
			name:     "empty",
			versions: nil,
			want:     "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, []string{tc.want}, versionsOf(tc.versions...))
		})
	}
}

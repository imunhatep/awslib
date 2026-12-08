package athena

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// the parameters of a CloudFront log table partitioned by hour, as Terraform writes them
var hourlyParams = map[string]string{
	"EXTERNAL":                          "TRUE",
	"projection.enabled":                "true",
	"projection.datehour.type":          "date",
	"projection.datehour.range":         "2026/01/01/00,NOW",
	"projection.datehour.format":        "yyyy/MM/dd/HH",
	"projection.datehour.interval":      "1",
	"projection.datehour.interval.unit": "HOURS",
	"storage.location.template":         "s3://live-logs/logs/${datehour}",
}

var testNow = time.Date(2026, 8, 14, 12, 34, 56, 0, time.UTC)

func str(s string) *string { return &s }

func exact(v string) Range {
	return Range{Low: Marker{Value: str(v), Bound: BoundExactly}, High: Marker{Value: str(v), Bound: BoundExactly}}
}

func constraint(ranges ...Range) ColumnConstraint {
	return ColumnConstraint{ColumnName: "datehour", Type: "varchar", Domain: Domain{Ranges: ranges}}
}

func TestParseProjection(t *testing.T) {
	p, err := ParseProjection(hourlyParams, "s3://live-logs")
	require.NoError(t, err)

	require.True(t, p.Enabled)
	require.Contains(t, p.Dates, "datehour")
	assert.Empty(t, p.OtherColumns)

	d := p.Dates["datehour"]
	assert.Equal(t, "HOURS", d.Unit)
	assert.Equal(t, 1, d.Interval)
	assert.Equal(t, time.Hour, d.Step())
	assert.Equal(t, "2026/08/14/09", d.Render(time.Date(2026, 8, 14, 9, 59, 0, 0, time.UTC)))

	assert.Equal(t, "s3://live-logs/logs/2026/08/14/09/", p.Location("datehour", "2026/08/14/09"))
}

func TestParseProjectionDisabledAndOtherTypes(t *testing.T) {
	p, err := ParseProjection(map[string]string{"EXTERNAL": "TRUE"}, "s3://b")
	require.NoError(t, err)
	assert.False(t, p.Enabled)

	p, err = ParseProjection(map[string]string{
		"projection.enabled":       "TRUE",
		"projection.region.type":   "enum",
		"projection.region.values": "a,b",
		"projection.day.type":      "date",
		"projection.day.format":    "yyyy-MM-dd",
		"projection.day.range":     "NOW-3YEARS,NOW",
	}, "s3://b/t/")
	require.NoError(t, err)
	assert.Equal(t, []string{"region"}, p.OtherColumns)
	assert.Equal(t, "DAYS", p.Dates["day"].Unit, "the unit is inferred from the finest field of the format")
	assert.Equal(t, "s3://b/t/day=2026-08-14/", p.Location("day", "2026-08-14"), "no template: the Hive layout")
}

func TestParseProjectionRejectsWhatItCannotRender(t *testing.T) {
	for name, params := range map[string]map[string]string{
		"no format":       {"projection.enabled": "true", "projection.d.type": "date", "projection.d.range": "2026,NOW"},
		"unknown field":   {"projection.enabled": "true", "projection.d.type": "date", "projection.d.format": "yyyy-DDD", "projection.d.range": "NOW,NOW"},
		"underscore":      {"projection.enabled": "true", "projection.d.type": "date", "projection.d.format": "yyyy_MM", "projection.d.range": "NOW,NOW"},
		"bad range":       {"projection.enabled": "true", "projection.d.type": "date", "projection.d.format": "yyyy", "projection.d.range": "2026"},
		"bad unit":        {"projection.enabled": "true", "projection.d.type": "date", "projection.d.format": "yyyy", "projection.d.range": "NOW,NOW", "projection.d.interval.unit": "FORTNIGHTS"},
		"bad interval":    {"projection.enabled": "true", "projection.d.type": "date", "projection.d.format": "yyyy", "projection.d.range": "NOW,NOW", "projection.d.interval": "0"},
		"unknown zone":    {"projection.enabled": "true", "projection.d.type": "date", "projection.d.format": "yyyy", "projection.d.range": "NOW,NOW", "projection.d.timezone": "Mars/Olympus"},
		"unterminated 'x": {"projection.enabled": "true", "projection.d.type": "date", "projection.d.format": "yyyy'T", "projection.d.range": "NOW,NOW"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseProjection(params, "s3://b")
			assert.Error(t, err)
		})
	}
}

func TestDateProjectionValues(t *testing.T) {
	p, err := ParseProjection(hourlyParams, "")
	require.NoError(t, err)
	d := p.Dates["datehour"]

	t.Run("one hour", func(t *testing.T) {
		values, err := d.Values(testNow, constraint(exact("2026/08/14/09")))
		require.NoError(t, err)
		assert.Equal(t, []string{"2026/08/14/09"}, values)
	})

	t.Run("an hour that does not exist", func(t *testing.T) {
		values, err := d.Values(testNow, constraint(exact("2026/08/14/9")))
		require.NoError(t, err)
		assert.Empty(t, values)
	})

	t.Run("between, inclusive", func(t *testing.T) {
		values, err := d.Values(testNow, constraint(Range{
			Low:  Marker{Value: str("2026/08/13/22"), Bound: BoundExactly},
			High: Marker{Value: str("2026/08/14/01"), Bound: BoundExactly},
		}))
		require.NoError(t, err)
		assert.Equal(t, []string{"2026/08/13/22", "2026/08/13/23", "2026/08/14/00", "2026/08/14/01"}, values)
	})

	t.Run("exclusive bounds", func(t *testing.T) {
		values, err := d.Values(testNow, constraint(Range{
			Low:  Marker{Value: str("2026/08/13/22"), Bound: BoundAbove},
			High: Marker{Value: str("2026/08/14/01"), Bound: BoundBelow},
		}))
		require.NoError(t, err)
		assert.Equal(t, []string{"2026/08/13/23", "2026/08/14/00"}, values)
	})

	t.Run("a day prefix bound reaches every hour of the day", func(t *testing.T) {
		// datehour >= '2026/08/14' AND datehour < '2026/08/15'
		values, err := d.Values(testNow, constraint(Range{
			Low:  Marker{Value: str("2026/08/14"), Bound: BoundExactly},
			High: Marker{Value: str("2026/08/15"), Bound: BoundBelow},
		}))
		require.NoError(t, err)
		assert.Len(t, values, 13, "00..12: the range ends at now")
		assert.Equal(t, "2026/08/14/12", values[len(values)-1])
	})

	t.Run("open ended low bound runs to the start of the range", func(t *testing.T) {
		values, err := d.Values(testNow, constraint(Range{High: Marker{Value: str("2026/01/01/02"), Bound: BoundExactly}}))
		require.NoError(t, err)
		assert.Equal(t, []string{"2026/01/01/00", "2026/01/01/01", "2026/01/01/02"}, values)
	})

	t.Run("several ranges", func(t *testing.T) {
		values, err := d.Values(testNow, constraint(exact("2026/08/14/11"), exact("2026/08/01/00")))
		require.NoError(t, err)
		assert.Equal(t, []string{"2026/08/01/00", "2026/08/14/11"}, values, "oldest first")
	})

	t.Run("future hours are not partitions yet", func(t *testing.T) {
		values, err := d.Values(testNow, constraint(Range{Low: Marker{Value: str("2026/08/14/11"), Bound: BoundExactly}}))
		require.NoError(t, err)
		assert.Equal(t, []string{"2026/08/14/11", "2026/08/14/12"}, values)
	})
}

func TestDateProjectionRelativeRange(t *testing.T) {
	p, err := ParseProjection(map[string]string{
		"projection.enabled":           "true",
		"projection.day.type":          "date",
		"projection.day.format":        "yyyy-MM-dd",
		"projection.day.range":         "NOW-2DAYS,NOW",
		"projection.day.interval":      "1",
		"projection.day.interval.unit": "DAYS",
	}, "s3://b")
	require.NoError(t, err)

	values, err := p.Dates["day"].Values(testNow, constraint(Range{}))
	require.NoError(t, err)
	assert.Equal(t, []string{"2026-08-12", "2026-08-13", "2026-08-14"}, values)
}

func TestRangeContainsString(t *testing.T) {
	r := Range{Low: Marker{Value: str("b"), Bound: BoundAbove}, High: Marker{Value: str("d"), Bound: BoundExactly}}
	assert.False(t, r.ContainsString("b"))
	assert.True(t, r.ContainsString("c"))
	assert.True(t, r.ContainsString("d"))
	assert.False(t, r.ContainsString("e"))
	assert.True(t, Range{}.Unbounded())
	assert.True(t, Range{}.ContainsString("anything"))
}

func TestParseIOPlanFormats(t *testing.T) {
	t.Run("write", func(t *testing.T) {
		plan, err := ParseIOPlan(`{"inputTableColumnInfos":[],"outputTable":{"catalog":"awsdatacatalog","schemaTable":{"schema":"db","table":"copy"}}}`)
		require.NoError(t, err)
		require.NotNil(t, plan.Output)
		assert.Equal(t, "copy", plan.Output.Table())
	})

	t.Run("legacy column constraints", func(t *testing.T) {
		plan, err := ParseIOPlan(`{"inputTableColumnInfos":[{"table":{"catalog":"awsdatacatalog","schemaTable":{"schema":"db","table":"t"}},
			"columnConstraints":[{"columnName":"dt","type":"varchar","domain":{"nullsAllowed":false,"ranges":[{"low":{"value":"a","bound":"EXACTLY"},"high":{"value":"a","bound":"EXACTLY"}}]}}]}]}`)
		require.NoError(t, err)

		c, ok := plan.Inputs[0].Column("dt")
		require.True(t, ok)
		assert.True(t, c.ContainsString("a"))
	})

	t.Run("no constraint on the column", func(t *testing.T) {
		plan, err := ParseIOPlan(`{"inputTableColumnInfos":[{"table":{"catalog":"awsdatacatalog","schemaTable":{"schema":"db","table":"t"}},"constraint":{"none":false,"columnConstraints":[]}}]}`)
		require.NoError(t, err)

		_, ok := plan.Inputs[0].Column("dt")
		assert.False(t, ok)
	})

	t.Run("garbage", func(t *testing.T) {
		_, err := ParseIOPlan("Fragment 0 [SINGLE]")
		assert.Error(t, err)

		_, err = ParseIOPlan("  ")
		assert.Error(t, err)
	})
}

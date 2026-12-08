package athena

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-errors/errors"
)

// maxProjectionSteps bounds the walk over a date projection's range: about 570 years of hourly
// partitions, far past any real table, and still a fraction of a second.
const maxProjectionSteps = 5_000_000

// Projection is a table's partition projection, read from its Glue table parameters: the partition
// values Athena computes instead of reading them from the catalog, and the S3 location of each.
//
// Only date-typed projections are understood in full (DateProjection); a column of another
// projection type is listed in OtherColumns so a caller can refuse what it cannot reason about.
type Projection struct {
	Enabled bool

	// Dates holds the date-typed projected columns, by lowercased column name.
	Dates map[string]DateProjection

	// OtherColumns are projected columns of any other type (enum, integer, injected).
	OtherColumns []string

	// LocationTemplate is storage.location.template, e.g. s3://bucket/logs/${datehour}; empty means
	// the Hive layout under the table location, <location>/<column>=<value>/.
	LocationTemplate string

	// TableLocation is the table's StorageDescriptor location.
	TableLocation string
}

// DateProjection is one date-typed projected column: values are Format-rendered instants from
// RangeStart to RangeEnd, Interval Unit apart.
type DateProjection struct {
	Column     string
	Format     string // Java DateTimeFormatter pattern, as Athena takes it
	RangeStart string
	RangeEnd   string
	Interval   int
	Unit       string // YEARS, MONTHS, WEEKS, DAYS, HOURS, MINUTES or SECONDS

	layout   string
	timeZone *time.Location
}

// ParseProjection reads the partition projection of a table from its Glue parameters. A table
// without projection.enabled=true returns Enabled=false and no error.
func ParseProjection(parameters map[string]string, tableLocation string) (Projection, error) {
	p := Projection{
		Dates:            map[string]DateProjection{},
		LocationTemplate: parameters["storage.location.template"],
		TableLocation:    tableLocation,
	}

	params := make(map[string]string, len(parameters))
	for k, v := range parameters {
		params[strings.ToLower(k)] = strings.TrimSpace(v)
	}

	if !strings.EqualFold(params["projection.enabled"], "true") {
		return p, nil
	}

	p.Enabled = true

	for key, typ := range params {
		if !strings.HasPrefix(key, "projection.") || !strings.HasSuffix(key, ".type") {
			continue
		}

		column := strings.TrimSuffix(strings.TrimPrefix(key, "projection."), ".type")
		if column == "" {
			continue
		}

		if !strings.EqualFold(typ, "date") {
			p.OtherColumns = append(p.OtherColumns, column)
			continue
		}

		d, err := parseDateProjection(column, params)
		if err != nil {
			return p, err
		}

		p.Dates[column] = d
	}

	sort.Strings(p.OtherColumns)

	return p, nil
}

func parseDateProjection(column string, params map[string]string) (DateProjection, error) {
	get := func(name string) string { return params["projection."+column+"."+name] }

	d := DateProjection{
		Column:   column,
		Format:   get("format"),
		Interval: 1,
		Unit:     strings.ToUpper(get("interval.unit")),
		timeZone: time.UTC,
	}

	if d.Format == "" {
		return d, errors.Errorf("date projection %s has no format", column)
	}

	layout, finest, err := javaDateLayout(d.Format)
	if err != nil {
		return d, errors.Errorf("date projection %s: %v", column, err)
	}

	d.layout = layout

	bounds := strings.Split(get("range"), ",")
	if len(bounds) != 2 {
		return d, errors.Errorf("date projection %s: range %q is not <start>,<end>", column, get("range"))
	}

	d.RangeStart, d.RangeEnd = strings.TrimSpace(bounds[0]), strings.TrimSpace(bounds[1])

	if v := get("interval"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return d, errors.Errorf("date projection %s: interval %q is not a positive integer", column, v)
		}

		d.Interval = n
	}

	// Athena infers the unit from the format when it is not given: the finest field rendered
	d.Unit = strings.TrimSuffix(d.Unit, "S")
	if d.Unit == "" {
		d.Unit = finest
	}

	if _, ok := unitSteps[d.Unit]; !ok {
		return d, errors.Errorf("date projection %s: unsupported interval unit %q", column, get("interval.unit"))
	}

	d.Unit += "S"

	if tz := get("timezone"); tz != "" {
		loc, err := time.LoadLocation(tz)
		if err != nil {
			return d, errors.Errorf("date projection %s: unknown timezone %q", column, tz)
		}

		d.timeZone = loc
	}

	return d, nil
}

// unitSteps advances a time by n of a projection unit (singular, upper case).
var unitSteps = map[string]func(time.Time, int) time.Time{
	"YEAR":   func(t time.Time, n int) time.Time { return t.AddDate(n, 0, 0) },
	"MONTH":  func(t time.Time, n int) time.Time { return t.AddDate(0, n, 0) },
	"WEEK":   func(t time.Time, n int) time.Time { return t.AddDate(0, 0, 7*n) },
	"DAY":    func(t time.Time, n int) time.Time { return t.AddDate(0, 0, n) },
	"HOUR":   func(t time.Time, n int) time.Time { return t.Add(time.Duration(n) * time.Hour) },
	"MINUTE": func(t time.Time, n int) time.Time { return t.Add(time.Duration(n) * time.Minute) },
	"SECOND": func(t time.Time, n int) time.Time { return t.Add(time.Duration(n) * time.Second) },
}

// Step is the time between two adjacent partitions.
func (d DateProjection) Step() time.Duration {
	base := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	return unitSteps[strings.TrimSuffix(d.Unit, "S")](base, d.Interval).Sub(base)
}

// Render formats an instant the way the projection names its partitions.
func (d DateProjection) Render(t time.Time) string {
	return t.In(d.timeZone).Format(d.layout)
}

// Parse reads a partition value back into the instant it names.
func (d DateProjection) Parse(value string) (time.Time, error) {
	return time.ParseInLocation(d.layout, value, d.timeZone)
}

// Values returns, oldest first, every partition value in the projection's range, as of now, that
// satisfies the constraint. Values are compared as strings, the way the engine compares a varchar
// partition column, so the answer is right however the predicate was written as long as the
// format renders instants in sortable order (largest field first, zero padded), which is what a
// date projection format is in practice.
func (d DateProjection) Values(now time.Time, c ColumnConstraint) ([]string, error) {
	start, err := d.resolveBound(d.RangeStart, now)
	if err != nil {
		return nil, err
	}

	end, err := d.resolveBound(d.RangeEnd, now)
	if err != nil {
		return nil, err
	}

	step := unitSteps[strings.TrimSuffix(d.Unit, "S")]

	var values []string
	seen := map[string]bool{}

	for i, t := 0, start; !t.After(end); i, t = i+1, step(start, (i+1)*d.Interval) {
		if i >= maxProjectionSteps {
			return nil, errors.Errorf("date projection %s spans more than %d partitions", d.Column, maxProjectionSteps)
		}

		v := d.Render(t)
		if seen[v] || !c.ContainsString(v) {
			continue
		}

		seen[v] = true
		values = append(values, v)
	}

	return values, nil
}

var relativeBound = regexp.MustCompile(`(?i)^NOW\s*(?:([+-])\s*(\d+)\s*([A-Z]+?)S?)?$`)

// resolveBound turns a range bound, a formatted date or NOW[+-]<n><unit>, into an instant.
func (d DateProjection) resolveBound(bound string, now time.Time) (time.Time, error) {
	if m := relativeBound.FindStringSubmatch(strings.TrimSpace(bound)); m != nil {
		t := now
		if m[1] != "" {
			n, _ := strconv.Atoi(m[2])
			if m[1] == "-" {
				n = -n
			}

			step, ok := unitSteps[strings.ToUpper(m[3])]
			if !ok {
				return time.Time{}, errors.Errorf("date projection %s: unsupported unit in range bound %q", d.Column, bound)
			}

			t = step(t, n)
		}

		// truncate to the format's resolution, so the walk lands on partition boundaries
		return d.Parse(d.Render(t))
	}

	t, err := d.Parse(bound)
	if err != nil {
		return time.Time{}, errors.Errorf("date projection %s: range bound %q does not match format %q", d.Column, bound, d.Format)
	}

	return t, nil
}

// Location returns the S3 location of the partition where column has value, for a table
// partitioned on that column alone. It ends in a slash: the partition is a prefix of objects.
func (p Projection) Location(column, value string) string {
	var loc string

	if p.LocationTemplate != "" {
		loc = strings.ReplaceAll(p.LocationTemplate, "${"+column+"}", value)
	} else {
		loc = strings.TrimSuffix(p.TableLocation, "/") + "/" + column + "=" + value
	}

	if !strings.HasSuffix(loc, "/") {
		loc += "/"
	}

	return loc
}

// javaDateLayout converts a Java DateTimeFormatter pattern into a Go time layout, and names the
// finest unit it renders. Only the fields date projections use are supported.
func javaDateLayout(pattern string) (string, string, error) {
	tokens := []struct {
		java, gol, unit string
	}{
		{"yyyy", "2006", "YEAR"},
		{"yy", "06", "YEAR"},
		{"MM", "01", "MONTH"},
		{"dd", "02", "DAY"},
		{"HH", "15", "HOUR"},
		{"mm", "04", "MINUTE"},
		{"ss", "05", "SECOND"},
	}
	rank := map[string]int{"YEAR": 0, "MONTH": 1, "DAY": 2, "HOUR": 3, "MINUTE": 4, "SECOND": 5}

	var b strings.Builder
	finest := ""

	for i := 0; i < len(pattern); {
		c := pattern[i]

		if c == '\'' {
			end := strings.IndexByte(pattern[i+1:], '\'')
			if end < 0 {
				return "", "", errors.Errorf("unterminated quote in format %q", pattern)
			}

			b.WriteString(pattern[i+1 : i+1+end])
			i += end + 2

			continue
		}

		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			matched := false

			for _, t := range tokens {
				if strings.HasPrefix(pattern[i:], t.java) {
					next := i + len(t.java)
					if next < len(pattern) && pattern[next] == c {
						continue // a longer run of the same letter, e.g. yyy
					}

					b.WriteString(t.gol)
					if finest == "" || rank[t.unit] > rank[finest] {
						finest = t.unit
					}

					i = next
					matched = true

					break
				}
			}

			if !matched {
				return "", "", errors.Errorf("unsupported field at %q in format %q", pattern[i:], pattern)
			}

			continue
		}

		// Go would read digits, and _ before a digit, as layout fields
		if (c >= '0' && c <= '9') || c == '_' {
			return "", "", errors.Errorf("digit or underscore in format %q is ambiguous to the Go time layout", pattern)
		}

		b.WriteByte(c)
		i++
	}

	if finest == "" {
		return "", "", errors.Errorf("format %q renders no date field", pattern)
	}

	return b.String(), finest, nil
}

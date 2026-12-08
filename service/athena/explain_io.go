package athena

import (
	"encoding/json"
	"strings"

	"github.com/go-errors/errors"
)

// IOPlan is the result of EXPLAIN (TYPE IO, FORMAT JSON): what a statement reads and writes, as
// the planner sees it after pushing predicates down. It is how a caller learns, without running a
// query, which tables it touches and which partitions of them.
type IOPlan struct {
	Inputs []IOTable `json:"inputTableColumnInfos"`

	// Output is the table the statement writes; nil for a read-only statement.
	Output *TableName `json:"outputTable,omitempty"`
}

// TableName is a table in a catalog. Athena names the Glue Data Catalog "awsdatacatalog".
type TableName struct {
	Catalog     string `json:"catalog"`
	SchemaTable struct {
		Schema string `json:"schema"`
		Table  string `json:"table"`
	} `json:"schemaTable"`
}

func (t TableName) Schema() string { return t.SchemaTable.Schema }
func (t TableName) Table() string  { return t.SchemaTable.Table }
func (t TableName) String() string {
	return t.Catalog + "." + t.SchemaTable.Schema + "." + t.SchemaTable.Table
}

// IOTable is one table a statement reads, with the constraint the planner derived for it. A table
// read twice under different predicates appears twice.
type IOTable struct {
	Table      TableName    `json:"table"`
	Constraint IOConstraint `json:"constraint"`

	// LegacyConstraints is where older (Presto-based) engines put the column constraints, directly
	// on the table; Constraints() merges both spellings.
	LegacyConstraints []ColumnConstraint `json:"columnConstraints,omitempty"`
}

// IOConstraint is the predicate the planner pushed into a table scan, per column. None means the
// predicate can never hold, so the scan reads nothing.
type IOConstraint struct {
	None              bool               `json:"none"`
	ColumnConstraints []ColumnConstraint `json:"columnConstraints"`
}

// Constraints returns the table's column constraints, whichever plan format carried them.
func (t IOTable) Constraints() []ColumnConstraint {
	if len(t.Constraint.ColumnConstraints) > 0 {
		return t.Constraint.ColumnConstraints
	}

	return t.LegacyConstraints
}

// Column returns the constraint on one column, matched case-insensitively (Athena lowercases
// identifiers), and whether there is one. No constraint means the scan reads every value.
func (t IOTable) Column(name string) (ColumnConstraint, bool) {
	for _, c := range t.Constraints() {
		if strings.EqualFold(c.ColumnName, name) {
			return c, true
		}
	}

	return ColumnConstraint{}, false
}

// ColumnConstraint is the set of values a scan may read from one column: the union of Ranges.
type ColumnConstraint struct {
	ColumnName string `json:"columnName"`
	Type       string `json:"type"`
	Domain     Domain `json:"domain"`
}

type Domain struct {
	NullsAllowed bool    `json:"nullsAllowed"`
	Ranges       []Range `json:"ranges"`
}

// Range is an interval of column values. A marker without a value is unbounded on that side.
type Range struct {
	Low  Marker `json:"low"`
	High Marker `json:"high"`
}

// Marker bounds a range. Bound is EXACTLY (inclusive), ABOVE or BELOW: a low marker ABOVE v
// excludes v, a high marker BELOW v excludes v.
type Marker struct {
	Value *string `json:"value,omitempty"`
	Bound string  `json:"bound"`
}

const (
	BoundExactly = "EXACTLY"
	BoundAbove   = "ABOVE"
	BoundBelow   = "BELOW"
)

// Unbounded reports a range with no value on either side: it constrains nothing.
func (r Range) Unbounded() bool {
	return r.Low.Value == nil && r.High.Value == nil
}

// ContainsString reports whether v lies in the range under string ordering, which is how the
// engine compares varchar values (byte-wise UTF-8, the same order as Go's string comparison).
func (r Range) ContainsString(v string) bool {
	if lo := r.Low.Value; lo != nil {
		if v < *lo || (v == *lo && r.Low.Bound == BoundAbove) {
			return false
		}
	}

	if hi := r.High.Value; hi != nil {
		if v > *hi || (v == *hi && r.High.Bound == BoundBelow) {
			return false
		}
	}

	return true
}

// ContainsString reports whether v satisfies the constraint: lies in any of its ranges.
func (c ColumnConstraint) ContainsString(v string) bool {
	for _, r := range c.Domain.Ranges {
		if r.ContainsString(v) {
			return true
		}
	}

	return false
}

// Bounded reports whether every range has both ends: whether the constraint selects a finite
// interval of an ordered column.
func (c ColumnConstraint) Bounded() bool {
	if len(c.Domain.Ranges) == 0 {
		return false
	}

	for _, r := range c.Domain.Ranges {
		if r.Low.Value == nil || r.High.Value == nil {
			return false
		}
	}

	return true
}

// ParseIOPlan parses the text of an EXPLAIN (TYPE IO, FORMAT JSON) result.
func ParseIOPlan(text string) (IOPlan, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return IOPlan{}, errors.Errorf("empty EXPLAIN (TYPE IO) result")
	}

	var plan IOPlan
	if err := json.Unmarshal([]byte(text), &plan); err != nil {
		return IOPlan{}, errors.Errorf("cannot parse EXPLAIN (TYPE IO) result: %v", err)
	}

	return plan, nil
}

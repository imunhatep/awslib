# Athena queries

`service/athena` runs Athena SQL queries next to its workgroup and data catalog
listings, and gives a caller what it needs to bound a query's cost **before** the
query is billed: the workgroup's per-query scan cutoff, the input/output plan of a
statement, and the partitions a predicate selects on a partition-projected table.
Two helpers in other packages complete the picture: `glue.GetTable` for a table's
definition, and `s3.FetchPrefixUsage` for the bytes under a prefix.

## Running a query

```go
repo := athena.NewAthenaRepository(ctx, client)

res, err := repo.RunQuery(&awsathena.StartQueryExecutionInput{
    QueryString: aws.String("SELECT host, count(*) c FROM logs WHERE datehour = '2026/08/14/10' GROUP BY host"),
    WorkGroup:   aws.String("logs"),
    QueryExecutionContext: &types.QueryExecutionContext{Database: aws.String("live_cloudfront")},
}, 100) // read at most 100 rows; 0 reads all

var failed *athena.QueryFailedError
if errors.As(err, &failed) {
    // FAILED or CANCELLED: failed.Reason, failed.DataScannedBytes (billed)
}

for _, row := range res.Rows {
    // row[i] is *string; nil is SQL NULL
}
```

- `RunQuery` starts the query, polls `GetQueryExecution` (500ms growing to 5s,
  `WithPollInterval`), and reads `GetQueryResults` pages up to `maxRows`.
  `Truncated` says rows were left unread. `DataScannedBytes`, the execution
  times and the statement type come from the final `GetQueryExecution`.
- **An abandoned query is stopped.** When the repository context ends or a poll
  fails, `StopQueryExecution` is sent on a detached context (10s), because a
  query nobody reads keeps scanning and billing. A query that ended `FAILED` or
  `CANCELLED` is not stopped again.
- **Only `SUCCEEDED` returns a nil error.** Any other final state is a
  `*QueryFailedError`, including a query the workgroup's scan cutoff cancelled.
- The header row a DML result starts with is dropped, but only when it repeats
  the column names, so a first row that only looks like one is kept.
- `StartQuery` / `WaitForQuery` / `ReadQueryResults` / `StopQuery` are the
  handle-based split. `WaitForQuery` does not stop a query when it gives up,
  because its caller started the query and owns it.
- None of these is cached (`generate-cached` wraps only `Get*`/`List*`). A query
  over a window that ends now has a different answer on every run.

Metrics are labelled `cfg.ResourceTypeAthenaQuery`, a label-only type kept out
of `ResourceTypeList`.

## Bounding the cost before running

### The workgroup

`DescribeWorkGroup(name)` returns the workgroup uncached, including
`Configuration.BytesScannedCutoffPerQuery`: the per-query limit AWS enforces
itself.

### The plan: `ExplainIO`

```go
plan, _, err := repo.ExplainIO(input) // runs EXPLAIN (TYPE IO, FORMAT JSON) <query>
plan.Output              // *TableName the statement writes, nil for a read
for _, in := range plan.Inputs {
    in.Table             // catalog, schema, table
    c, ok := in.Column("datehour")   // the constraint the planner derived, if any
    c.ContainsString("2026/08/14/10")
}
```

The plan is Athena's own parse of the statement, so it is the authoritative
answer to "does this write" and "which tables does this read", which no lexer
can give. Athena plans the statement without reading table data. `ParseIOPlan`
accepts Trino's format (`constraint.columnConstraints`) and the older one with
`columnConstraints` on the table. `Constraint.None` means the predicate can
never hold, so the scan reads nothing.

### The partitions: `ParseProjection`

```go
t, _ := glue.NewGlueRepository(ctx, client).GetTable("live_cloudfront", "logs")
p, _ := athena.ParseProjection(t.Parameters, aws.ToString(t.StorageDescriptor.Location))

d := p.Dates["datehour"]                 // projection.datehour.type=date
values, _ := d.Values(time.Now(), c)     // the partitions the constraint selects, oldest first
loc := p.Location("datehour", values[0]) // s3://bucket/logs/2026/08/14/10/
```

`Values` walks the projection's range (absolute dates or `NOW[+-]<n><unit>`) at
its interval and keeps the values the constraint admits, comparing **as strings**,
the way the engine compares a varchar partition column. Prefix bounds
(`>= '2026/08/14' AND < '2026/08/15'`) and `IN` lists therefore select exactly the
partitions Athena reads, with no predicate parsing. The Java date format is
translated to a Go layout for the fields date projections use
(`yyyy MM dd HH mm ss`, quoted literals). A format with an unsupported field, or
with a digit or `_` that Go would misread, is an error rather than a wrong
rendering. `Location` fills `storage.location.template`, or falls back to the
Hive `<col>=<value>/` layout.

### The bytes: `s3.FetchPrefixUsage`

`FetchPrefixUsage(bucket, prefix, stopAbove)` sums `ListObjectsV2` pages and
stops as soon as the sum passes `stopAbove` (`Complete=false`), because a
budget check needs to know that the budget is exceeded, not by how much. A
bucket in another region is followed once, to the region S3 names in the
`X-Amz-Bucket-Region` header of its redirect. Not cached.

For text formats (JSON, CSV, the log tables CloudFront and WAF deliver) Athena
reads every byte of every file in the partitions it touches, so this sum is the
scan. For Parquet and ORC it is an upper bound.

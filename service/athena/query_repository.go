package athena

import (
	"context"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsathena "github.com/aws/aws-sdk-go-v2/service/athena"
	"github.com/aws/aws-sdk-go-v2/service/athena/types"
	"github.com/go-errors/errors"
	"github.com/imunhatep/awslib/metrics"
	ccfg "github.com/imunhatep/awslib/service/cfg"
	"github.com/rs/zerolog/log"
)

const (
	// DefaultQueryPollMin and DefaultQueryPollMax bound the delay between two GetQueryExecution
	// polls while a query runs. The delay grows by half each poll, as for Logs Insights.
	DefaultQueryPollMin = 500 * time.Millisecond
	DefaultQueryPollMax = 5 * time.Second

	// resultsPageSize is the largest page GetQueryResults returns.
	resultsPageSize int32 = 1000

	// stopQueryTimeout bounds the StopQueryExecution sent for an abandoned query, which runs on a
	// context detached from the repository's: the usual reason to abandon one is that context ending.
	stopQueryTimeout = 10 * time.Second

	// explainIOPrefix turns a query into a request for its input/output plan: the tables it reads,
	// the constraints the engine derived for each, and the table it writes, if any. Athena plans the
	// statement without running it.
	explainIOPrefix = "EXPLAIN (TYPE IO, FORMAT JSON) "
)

// queryAPI is the part of the SDK client query executions need; tests substitute it.
type queryAPI interface {
	StartQueryExecution(context.Context, *awsathena.StartQueryExecutionInput, ...func(*awsathena.Options)) (*awsathena.StartQueryExecutionOutput, error)
	GetQueryExecution(context.Context, *awsathena.GetQueryExecutionInput, ...func(*awsathena.Options)) (*awsathena.GetQueryExecutionOutput, error)
	GetQueryResults(context.Context, *awsathena.GetQueryResultsInput, ...func(*awsathena.Options)) (*awsathena.GetQueryResultsOutput, error)
	StopQueryExecution(context.Context, *awsathena.StopQueryExecutionInput, ...func(*awsathena.Options)) (*awsathena.StopQueryExecutionOutput, error)
	GetWorkGroup(context.Context, *awsathena.GetWorkGroupInput, ...func(*awsathena.Options)) (*awsathena.GetWorkGroupOutput, error)
}

func (r *AthenaRepository) queryAPIClient() queryAPI {
	if r.queryClient != nil {
		return r.queryClient
	}

	return r.athenaClient()
}

// WithPollInterval bounds the delay between two status polls while waiting on a query; passing the
// same value for both polls at a fixed rate. Zero keeps the default for that bound. It returns the
// repository for chaining.
func (r *AthenaRepository) WithPollInterval(min, max time.Duration) *AthenaRepository {
	r.pollMin = min
	r.pollMax = max

	return r
}

func (r *AthenaRepository) pollBounds() (time.Duration, time.Duration) {
	min, max := r.pollMin, r.pollMax
	if min <= 0 {
		min = DefaultQueryPollMin
	}
	if max <= 0 {
		max = DefaultQueryPollMax
	}
	if max < min {
		max = min
	}

	return min, max
}

// DescribeWorkGroup reads a workgroup's configuration: its per-query scan cutoff, whether that
// configuration is enforced over the client's, where results go. Not cached (the name keeps it out
// of generate-cached): a guard that checks the cutoff before a billed query must see the current one.
func (r *AthenaRepository) DescribeWorkGroup(name string) (types.WorkGroup, error) {
	r.countRequest("GetWorkGroup")

	out, err := r.queryAPIClient().GetWorkGroup(r.ctx, &awsathena.GetWorkGroupInput{WorkGroup: aws.String(name)})
	if err != nil {
		r.countError("GetWorkGroup")
		return types.WorkGroup{}, errors.New(err)
	}

	if out.WorkGroup == nil {
		return types.WorkGroup{}, errors.Errorf("GetWorkGroup returned no workgroup for %q", name)
	}

	return *out.WorkGroup, nil
}

// StartQuery starts a query and returns its execution ID. The query runs, and is billed, until it
// completes or StopQuery ends it; WaitForQuery waits for it and ReadQueryResults reads it. RunQuery
// does all three.
func (r *AthenaRepository) StartQuery(input *awsathena.StartQueryExecutionInput) (string, error) {
	r.countRequest("StartQueryExecution")

	out, err := r.queryAPIClient().StartQueryExecution(r.ctx, input)
	if err != nil {
		r.countError("StartQueryExecution")
		return "", errors.New(err)
	}

	return aws.ToString(out.QueryExecutionId), nil
}

// StopQuery cancels a query. Athena accepts it for a query that has already ended.
func (r *AthenaRepository) StopQuery(queryExecutionID string) error {
	return r.stopQuery(r.ctx, queryExecutionID)
}

func (r *AthenaRepository) stopQuery(ctx context.Context, queryExecutionID string) error {
	r.countRequest("StopQueryExecution")

	input := &awsathena.StopQueryExecutionInput{QueryExecutionId: aws.String(queryExecutionID)}
	if _, err := r.queryAPIClient().StopQueryExecution(ctx, input); err != nil {
		r.countError("StopQueryExecution")
		return errors.New(err)
	}

	return nil
}

// abandonQuery stops a query this repository started and will not read: it would otherwise keep
// scanning, and billing, until it finished. Best effort, on a context of its own.
func (r *AthenaRepository) abandonQuery(queryExecutionID string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), stopQueryTimeout)
	defer cancel()

	if err := r.stopQuery(ctx, queryExecutionID); err != nil {
		log.Debug().Err(err).Str("queryExecutionID", queryExecutionID).Msg("[AthenaRepository.abandonQuery] failed to stop query")
	}
}

// WaitForQuery polls a query until it leaves QUEUED and RUNNING and returns its final execution.
// A query that ends in any state but SUCCEEDED returns a *QueryFailedError. It does not stop the
// query when it gives up: the caller started it and decides.
func (r *AthenaRepository) WaitForQuery(queryExecutionID string) (types.QueryExecution, error) {
	delay, maxDelay := r.pollBounds()

	for {
		r.countRequest("GetQueryExecution")

		out, err := r.queryAPIClient().GetQueryExecution(r.ctx, &awsathena.GetQueryExecutionInput{
			QueryExecutionId: aws.String(queryExecutionID),
		})
		if err != nil {
			r.countError("GetQueryExecution")
			return types.QueryExecution{}, errors.New(err)
		}

		if out.QueryExecution == nil || out.QueryExecution.Status == nil {
			return types.QueryExecution{}, errors.Errorf("GetQueryExecution returned no status for query %s", queryExecutionID)
		}

		exec := *out.QueryExecution

		switch exec.Status.State {
		case types.QueryExecutionStateSucceeded:
			return exec, nil

		case types.QueryExecutionStateQueued, types.QueryExecutionStateRunning:
			log.Trace().
				Str("queryExecutionID", queryExecutionID).
				Str("state", string(exec.Status.State)).
				Dur("next", delay).
				Msg("[AthenaRepository.WaitForQuery] query not finished")

		default:
			// FAILED and CANCELLED, and any state this SDK does not know, which is not polled
			// for the hours a query may run
			return exec, errors.New(newQueryFailedError(queryExecutionID, exec))
		}

		if err := r.sleep(delay); err != nil {
			return exec, err
		}

		delay = min(delay*3/2, maxDelay)
	}
}

// ReadQueryResults reads the rows of a SUCCEEDED query, at most maxRows of them (zero or less
// reads all). Truncated reports that rows were left unread. The execution's statistics, which only
// GetQueryExecution reports, are not filled in; RunQuery does that.
func (r *AthenaRepository) ReadQueryResults(queryExecutionID string, statementType types.StatementType, maxRows int) (QueryResults, error) {
	res := r.newQueryResults(queryExecutionID)
	res.StatementType = statementType

	err := r.readRows(&res, maxRows)

	return res, err
}

// RunQuery runs a query to the end: start, wait, read up to maxRows rows (zero or less reads all).
// A query abandoned on the way, because the context ended or a poll failed, is stopped. Only a
// SUCCEEDED query returns a nil error; a failed one returns a *QueryFailedError, with the bytes it
// scanned before failing, which Athena bills.
//
// Reading fewer rows than the query returned costs nothing less: the query has scanned its data by
// the time the first row can be read.
func (r *AthenaRepository) RunQuery(input *awsathena.StartQueryExecutionInput, maxRows int) (QueryResults, error) {
	start := time.Now()
	res := r.newQueryResults("")

	queryExecutionID, err := r.StartQuery(input)
	if err != nil {
		return res, err
	}

	res.QueryExecutionID = queryExecutionID

	log.Debug().
		Str("queryExecutionID", queryExecutionID).
		Str("query", aws.ToString(input.QueryString)).
		Msg("[AthenaRepository.RunQuery] query started")

	exec, err := r.WaitForQuery(queryExecutionID)
	res.setExecution(exec)

	if err != nil {
		var failed *QueryFailedError
		if !errors.As(err, &failed) {
			// the poll failed or the context ended: the query may still be running
			r.abandonQuery(queryExecutionID)
		}

		return res, err
	}

	err = r.readRows(&res, maxRows)

	if metrics.AwsMetricsEnabled {
		metrics.AwsApiResourcesFetched.
			With(r.promLabels("GetQueryResults", ccfg.ResourceTypeAthenaQuery)).
			Add(float64(len(res.Rows)))

		metrics.AwsRepoCallDuration.
			With(r.promLabels("RunQuery", ccfg.ResourceTypeAthenaQuery)).
			Observe(time.Since(start).Seconds())
	}

	return res, err
}

// ExplainIO asks Athena for the input/output plan of the query in input: every table it would
// read, the constraints the planner derived on each table's columns (which is how a caller learns
// the partitions a query touches without running it), and the table it would write, if any.
//
// The statement is planned, not run, so it scans no table data; the returned QueryResults carries
// the EXPLAIN execution itself. The input is not modified.
func (r *AthenaRepository) ExplainIO(input *awsathena.StartQueryExecutionInput) (IOPlan, QueryResults, error) {
	explain := *input
	explain.QueryString = aws.String(explainIOPrefix + aws.ToString(input.QueryString))

	res, err := r.RunQuery(&explain, 0)
	if err != nil {
		return IOPlan{}, res, err
	}

	lines := make([]string, 0, len(res.Rows))
	for _, row := range res.Rows {
		if len(row) > 0 && row[0] != nil {
			lines = append(lines, *row[0])
		}
	}

	plan, err := ParseIOPlan(strings.Join(lines, "\n"))

	return plan, res, err
}

func (r *AthenaRepository) newQueryResults(queryExecutionID string) QueryResults {
	return QueryResults{
		AccountID:        r.client.GetAccountID(),
		Region:           r.client.GetRegion(),
		QueryExecutionID: queryExecutionID,
		Columns:          []Column{},
		Rows:             [][]*string{},
	}
}

// readRows reads result pages into res until maxRows rows are held (maxRows <= 0: all of them).
//
// The first row of a DML result repeats the column names; it is dropped when it does, so a row
// that merely looks like a header elsewhere is kept.
func (r *AthenaRepository) readRows(res *QueryResults, maxRows int) error {
	var token *string
	first := true

	for {
		pageSize := resultsPageSize
		if maxRows > 0 {
			// one row past the cap tells a truncated result from an exact fit, plus the header
			pageSize = int32(min(int(resultsPageSize), maxRows-len(res.Rows)+2))
		}

		r.countRequest("GetQueryResults")

		out, err := r.queryAPIClient().GetQueryResults(r.ctx, &awsathena.GetQueryResultsInput{
			QueryExecutionId: aws.String(res.QueryExecutionID),
			NextToken:        token,
			MaxResults:       aws.Int32(pageSize),
		})
		if err != nil {
			r.countError("GetQueryResults")
			return errors.New(err)
		}

		var rows []types.Row
		if out.ResultSet != nil {
			rows = out.ResultSet.Rows

			if first {
				res.Columns = newColumns(out.ResultSet.ResultSetMetadata)
				if res.StatementType == types.StatementTypeDml && len(rows) > 0 && isHeaderRow(rows[0], res.Columns) {
					rows = rows[1:]
				}
			}
		}

		first = false

		for i, row := range rows {
			if maxRows > 0 && len(res.Rows) >= maxRows {
				res.Truncated = true
				return nil
			}

			res.Rows = append(res.Rows, rowValues(row))

			// a full page whose last row fills the cap may still have more after it
			if maxRows > 0 && len(res.Rows) >= maxRows && (i < len(rows)-1 || aws.ToString(out.NextToken) != "") {
				res.Truncated = true
				return nil
			}
		}

		next := out.NextToken
		if aws.ToString(next) == "" {
			return nil
		}

		if token != nil && *next == *token {
			return errors.Errorf("GetQueryResults returned the same nextToken twice for query %s", res.QueryExecutionID)
		}

		token = next
	}
}

func newColumns(meta *types.ResultSetMetadata) []Column {
	if meta == nil {
		return []Column{}
	}

	cols := make([]Column, 0, len(meta.ColumnInfo))
	for _, c := range meta.ColumnInfo {
		cols = append(cols, Column{Name: aws.ToString(c.Name), Type: aws.ToString(c.Type)})
	}

	return cols
}

func isHeaderRow(row types.Row, cols []Column) bool {
	if len(row.Data) != len(cols) || len(cols) == 0 {
		return false
	}

	for i, d := range row.Data {
		if aws.ToString(d.VarCharValue) != cols[i].Name {
			return false
		}
	}

	return true
}

// rowValues keeps SQL NULL (a Datum without a value) apart from the empty string.
func rowValues(row types.Row) []*string {
	values := make([]*string, len(row.Data))
	for i, d := range row.Data {
		if d.VarCharValue != nil {
			v := *d.VarCharValue
			values[i] = &v
		}
	}

	return values
}

func (r *AthenaRepository) countRequest(method string) {
	if metrics.AwsMetricsEnabled {
		metrics.AwsApiRequests.With(r.promLabels(method, ccfg.ResourceTypeAthenaQuery)).Inc()
	}
}

func (r *AthenaRepository) countError(method string) {
	if metrics.AwsMetricsEnabled {
		metrics.AwsApiRequestErrors.With(r.promLabels(method, ccfg.ResourceTypeAthenaQuery)).Inc()
	}
}

func (r *AthenaRepository) sleep(d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-t.C:
		return nil
	case <-r.ctx.Done():
		return errors.New(r.ctx.Err())
	}
}

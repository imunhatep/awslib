package athena

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsathena "github.com/aws/aws-sdk-go-v2/service/athena"
	"github.com/aws/aws-sdk-go-v2/service/athena/types"
	"github.com/go-errors/errors"
	v3 "github.com/imunhatep/awslib/provider/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeAthena runs one query: runningPolls polls answer RUNNING, then the query ends in final with
// rows data rows (plus the header row a DML result starts with), served pageSize at a time.
type fakeAthena struct {
	runningPolls  int
	final         types.QueryExecutionState
	statementType types.StatementType
	rows          int
	scanned       int64
	pollErr       error
	planRows      []string // EXPLAIN output lines, returned for an EXPLAIN query

	mu         sync.Mutex
	polls      int
	stopCalls  int
	queries    []string
	maxResults []int32
}

func (f *fakeAthena) StartQueryExecution(_ context.Context, in *awsathena.StartQueryExecutionInput, _ ...func(*awsathena.Options)) (*awsathena.StartQueryExecutionOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, aws.ToString(in.QueryString))

	return &awsathena.StartQueryExecutionOutput{QueryExecutionId: aws.String("q-1")}, nil
}

func (f *fakeAthena) GetQueryExecution(_ context.Context, _ *awsathena.GetQueryExecutionInput, _ ...func(*awsathena.Options)) (*awsathena.GetQueryExecutionOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.polls++

	if f.pollErr != nil {
		return nil, f.pollErr
	}

	state := f.final
	if f.polls <= f.runningPolls {
		state = types.QueryExecutionStateRunning
	}

	exec := &types.QueryExecution{
		QueryExecutionId: aws.String("q-1"),
		WorkGroup:        aws.String("wg"),
		StatementType:    f.statementType,
		Status: &types.QueryExecutionStatus{
			State:             state,
			StateChangeReason: aws.String("reason-" + string(state)),
		},
		Statistics: &types.QueryExecutionStatistics{
			DataScannedInBytes:          aws.Int64(f.scanned),
			EngineExecutionTimeInMillis: aws.Int64(1500),
		},
	}

	return &awsathena.GetQueryExecutionOutput{QueryExecution: exec}, nil
}

func (f *fakeAthena) GetQueryResults(_ context.Context, in *awsathena.GetQueryResultsInput, _ ...func(*awsathena.Options)) (*awsathena.GetQueryResultsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	pageSize := int(aws.ToInt32(in.MaxResults))
	f.maxResults = append(f.maxResults, int32(pageSize))

	if f.planRows != nil {
		rows := make([]types.Row, 0, len(f.planRows))
		for _, line := range f.planRows {
			rows = append(rows, types.Row{Data: []types.Datum{{VarCharValue: aws.String(line)}}})
		}

		return &awsathena.GetQueryResultsOutput{ResultSet: &types.ResultSet{
			ResultSetMetadata: &types.ResultSetMetadata{ColumnInfo: []types.ColumnInfo{{Name: aws.String("Query Plan"), Type: aws.String("varchar")}}},
			Rows:              rows,
		}}, nil
	}

	// all rows, header first, as Athena serves a DML result
	all := []types.Row{{Data: []types.Datum{{VarCharValue: aws.String("host")}, {VarCharValue: aws.String("c")}}}}
	for i := 0; i < f.rows; i++ {
		var count *string
		if i%2 == 0 {
			count = aws.String(strconv.Itoa(i))
		}

		all = append(all, types.Row{Data: []types.Datum{{VarCharValue: aws.String(fmt.Sprintf("h%d", i))}, {VarCharValue: count}}})
	}

	offset := 0
	if in.NextToken != nil {
		offset, _ = strconv.Atoi(*in.NextToken)
	}

	end := min(offset+pageSize, len(all))
	out := &awsathena.GetQueryResultsOutput{ResultSet: &types.ResultSet{
		ResultSetMetadata: &types.ResultSetMetadata{ColumnInfo: []types.ColumnInfo{
			{Name: aws.String("host"), Type: aws.String("varchar")},
			{Name: aws.String("c"), Type: aws.String("bigint")},
		}},
		Rows: all[offset:end],
	}}

	if end < len(all) {
		out.NextToken = aws.String(strconv.Itoa(end))
	}

	return out, nil
}

func (f *fakeAthena) StopQueryExecution(_ context.Context, _ *awsathena.StopQueryExecutionInput, _ ...func(*awsathena.Options)) (*awsathena.StopQueryExecutionOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopCalls++

	return &awsathena.StopQueryExecutionOutput{}, nil
}

func (f *fakeAthena) GetWorkGroup(_ context.Context, in *awsathena.GetWorkGroupInput, _ ...func(*awsathena.Options)) (*awsathena.GetWorkGroupOutput, error) {
	return &awsathena.GetWorkGroupOutput{WorkGroup: &types.WorkGroup{
		Name:  in.WorkGroup,
		State: types.WorkGroupStateEnabled,
		Configuration: &types.WorkGroupConfiguration{
			BytesScannedCutoffPerQuery:    aws.Int64(200 << 30),
			EnforceWorkGroupConfiguration: aws.Bool(true),
		},
	}}, nil
}

func newTestRepo(ctx context.Context, api queryAPI) *AthenaRepository {
	repo := &AthenaRepository{ctx: ctx, client: &v3.Client{}, queryClient: api}
	return repo.WithPollInterval(time.Millisecond, time.Millisecond)
}

func query(sql string) *awsathena.StartQueryExecutionInput {
	return &awsathena.StartQueryExecutionInput{QueryString: aws.String(sql), WorkGroup: aws.String("wg")}
}

func TestRunQueryReadsEveryRowAndDropsTheHeader(t *testing.T) {
	api := &fakeAthena{runningPolls: 2, final: types.QueryExecutionStateSucceeded, statementType: types.StatementTypeDml, rows: 2500, scanned: 12345}

	res, err := newTestRepo(context.Background(), api).RunQuery(query("SELECT 1"), 0)
	require.NoError(t, err)

	assert.Equal(t, "q-1", res.QueryExecutionID)
	assert.Equal(t, types.QueryExecutionStateSucceeded, res.State)
	assert.Equal(t, int64(12345), res.DataScannedBytes)
	assert.Equal(t, 1500*time.Millisecond, res.EngineExecution)
	assert.Equal(t, []Column{{Name: "host", Type: "varchar"}, {Name: "c", Type: "bigint"}}, res.Columns)
	require.Len(t, res.Rows, 2500)
	assert.Equal(t, "h0", *res.Rows[0][0], "the header row is not data")
	assert.Equal(t, "0", *res.Rows[0][1])
	assert.Nil(t, res.Rows[1][1], "SQL NULL stays nil, not an empty string")
	assert.Equal(t, "h2499", *res.Rows[2499][0])
	assert.False(t, res.Truncated)
	assert.Equal(t, 3, api.polls)
	assert.Zero(t, api.stopCalls)
}

func TestRunQueryStopsReadingAtMaxRows(t *testing.T) {
	for _, tc := range []struct {
		name      string
		rows, max int
		truncated bool
		want      int
	}{
		{"fewer rows than the cap", 3, 10, false, 3},
		{"exactly the cap", 10, 10, false, 10},
		{"one past the cap", 11, 10, true, 10},
		{"many pages past the cap", 5000, 1500, true, 1500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &fakeAthena{final: types.QueryExecutionStateSucceeded, statementType: types.StatementTypeDml, rows: tc.rows}

			res, err := newTestRepo(context.Background(), api).RunQuery(query("SELECT 1"), tc.max)
			require.NoError(t, err)

			assert.Len(t, res.Rows, tc.want)
			assert.Equal(t, tc.truncated, res.Truncated)
			for _, size := range api.maxResults {
				assert.LessOrEqual(t, size, resultsPageSize)
				assert.Positive(t, size)
			}
		})
	}
}

func TestRunQueryFailureIsTypedAndNotStopped(t *testing.T) {
	api := &fakeAthena{runningPolls: 1, final: types.QueryExecutionStateFailed, scanned: 999}

	res, err := newTestRepo(context.Background(), api).RunQuery(query("SELECT 1"), 0)
	require.Error(t, err)

	var failed *QueryFailedError
	require.True(t, errors.As(err, &failed))
	assert.Equal(t, types.QueryExecutionStateFailed, failed.State)
	assert.Equal(t, "reason-FAILED", failed.Reason)
	assert.Equal(t, int64(999), failed.DataScannedBytes, "a failed query still bills what it scanned")
	assert.Equal(t, int64(999), res.DataScannedBytes)
	assert.Zero(t, api.stopCalls, "a FAILED query has already ended")
}

func TestRunQueryStopsAnAbandonedQuery(t *testing.T) {
	t.Run("poll error", func(t *testing.T) {
		api := &fakeAthena{pollErr: fmt.Errorf("throttled")}

		_, err := newTestRepo(context.Background(), api).RunQuery(query("SELECT 1"), 0)
		require.Error(t, err)
		assert.Equal(t, 1, api.stopCalls)
	})

	t.Run("context ends while running", func(t *testing.T) {
		api := &fakeAthena{runningPolls: 1 << 30, final: types.QueryExecutionStateSucceeded}

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()

		_, err := newTestRepo(ctx, api).RunQuery(query("SELECT 1"), 0)
		require.Error(t, err)
		assert.Equal(t, 1, api.stopCalls, "a query nobody reads keeps billing until stopped")
	})
}

func TestReadQueryResultsKeepsAFirstRowThatIsNotAHeader(t *testing.T) {
	api := &fakeAthena{planRows: []string{"line 1", "line 2"}}

	res, err := newTestRepo(context.Background(), api).ReadQueryResults("q-1", types.StatementTypeDml, 0)
	require.NoError(t, err)
	require.Len(t, res.Rows, 2)
	assert.Equal(t, "line 1", *res.Rows[0][0])
}

func TestDescribeWorkGroup(t *testing.T) {
	wg, err := newTestRepo(context.Background(), &fakeAthena{}).DescribeWorkGroup("live")
	require.NoError(t, err)
	assert.Equal(t, "live", aws.ToString(wg.Name))
	assert.Equal(t, int64(200<<30), aws.ToInt64(wg.Configuration.BytesScannedCutoffPerQuery))
}

const trinoIOPlan = `{
  "inputTableColumnInfos" : [ {
    "table" : {
      "catalog" : "awsdatacatalog",
      "schemaTable" : { "schema" : "live_cloudfront", "table" : "logs" }
    },
    "constraint" : {
      "none" : false,
      "columnConstraints" : [ {
        "columnName" : "datehour",
        "type" : "varchar",
        "domain" : {
          "nullsAllowed" : false,
          "ranges" : [ {
            "low" : { "value" : "2026/08/14/09", "bound" : "EXACTLY" },
            "high" : { "value" : "2026/08/14/11", "bound" : "EXACTLY" }
          } ]
        }
      } ]
    },
    "estimate" : { "outputRowCount" : "NaN", "outputSizeInBytes" : "NaN", "cpuCost" : "NaN", "maxMemory" : 0.0, "networkCost" : 0.0 }
  } ],
  "estimate" : { "outputRowCount" : "NaN", "outputSizeInBytes" : "NaN", "cpuCost" : "NaN", "maxMemory" : 0.0, "networkCost" : 0.0 }
}`

func TestExplainIOPrefixesTheQueryAndParsesThePlan(t *testing.T) {
	api := &fakeAthena{final: types.QueryExecutionStateSucceeded, statementType: types.StatementTypeUtility, planRows: splitLines(trinoIOPlan)}

	input := query("SELECT * FROM live_cloudfront.logs WHERE datehour BETWEEN '2026/08/14/09' AND '2026/08/14/11'")
	plan, res, err := newTestRepo(context.Background(), api).ExplainIO(input)
	require.NoError(t, err)

	assert.Equal(t, "EXPLAIN (TYPE IO, FORMAT JSON) "+aws.ToString(input.QueryString), api.queries[0])
	assert.Equal(t, "SELECT * FROM live_cloudfront.logs WHERE datehour BETWEEN '2026/08/14/09' AND '2026/08/14/11'", aws.ToString(input.QueryString), "the caller's input is not modified")
	assert.Equal(t, "q-1", res.QueryExecutionID)

	require.Len(t, plan.Inputs, 1)
	assert.Nil(t, plan.Output)
	assert.Equal(t, "awsdatacatalog.live_cloudfront.logs", plan.Inputs[0].Table.String())

	c, ok := plan.Inputs[0].Column("DateHour")
	require.True(t, ok)
	assert.True(t, c.Bounded())
	assert.True(t, c.ContainsString("2026/08/14/10"))
	assert.False(t, c.ContainsString("2026/08/14/12"))
}

func splitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			lines = append(lines, s[start:i])
			start = i + 1
		}
	}

	return append(lines, s[start:])
}

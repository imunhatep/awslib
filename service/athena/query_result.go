package athena

import (
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/athena/types"
	ptypes "github.com/imunhatep/awslib/provider/types"
)

// Column is one result column as Athena typed it.
type Column struct {
	Name string
	Type string
}

// QueryResults is a finished Athena query: its rows, and what it cost.
//
// Rows hold Athena's string rendering of every value; a nil cell is SQL NULL, which Athena keeps
// apart from the empty string. Arrays, maps and rows come back in Athena's own text form
// (`[{name=host, value=example.com}]`), not as JSON.
type QueryResults struct {
	AccountID ptypes.AwsAccountID
	Region    ptypes.AwsRegion

	QueryExecutionID string
	WorkGroup        string
	State            types.QueryExecutionState
	StatementType    types.StatementType
	SubstatementType string

	Columns []Column
	Rows    [][]*string

	// Truncated is set when the query returned more rows than were read.
	Truncated bool

	// DataScannedBytes is what Athena bills for (subject to its 10 MB per-query minimum).
	DataScannedBytes   int64
	EngineExecution    time.Duration
	QueueTime          time.Duration
	TotalExecutionTime time.Duration
	SubmittedAt        time.Time
	CompletedAt        time.Time
}

func (q *QueryResults) setExecution(exec types.QueryExecution) {
	if id := aws.ToString(exec.QueryExecutionId); id != "" {
		q.QueryExecutionID = id
	}

	q.WorkGroup = aws.ToString(exec.WorkGroup)
	q.StatementType = exec.StatementType
	q.SubstatementType = aws.ToString(exec.SubstatementType)

	if s := exec.Status; s != nil {
		q.State = s.State
		q.SubmittedAt = aws.ToTime(s.SubmissionDateTime)
		q.CompletedAt = aws.ToTime(s.CompletionDateTime)
	}

	if s := exec.Statistics; s != nil {
		q.DataScannedBytes = aws.ToInt64(s.DataScannedInBytes)
		q.EngineExecution = millis(s.EngineExecutionTimeInMillis)
		q.QueueTime = millis(s.QueryQueueTimeInMillis)
		q.TotalExecutionTime = millis(s.TotalExecutionTimeInMillis)
	}
}

func millis(v *int64) time.Duration {
	return time.Duration(aws.ToInt64(v)) * time.Millisecond
}

// QueryFailedError is a query that ended in a state other than SUCCEEDED. A query a workgroup's
// per-query scan cutoff cancelled ends here too, FAILED with a reason that says so.
type QueryFailedError struct {
	QueryExecutionID string
	State            types.QueryExecutionState
	Reason           string
	ErrorCategory    int32
	ErrorType        int32

	// DataScannedBytes is what the query scanned before it ended, which Athena bills.
	DataScannedBytes int64
}

func newQueryFailedError(queryExecutionID string, exec types.QueryExecution) *QueryFailedError {
	e := &QueryFailedError{QueryExecutionID: queryExecutionID}

	if s := exec.Status; s != nil {
		e.State = s.State
		e.Reason = aws.ToString(s.StateChangeReason)

		if ae := s.AthenaError; ae != nil {
			e.ErrorCategory = aws.ToInt32(ae.ErrorCategory)
			e.ErrorType = aws.ToInt32(ae.ErrorType)

			if e.Reason == "" {
				e.Reason = aws.ToString(ae.ErrorMessage)
			}
		}
	}

	if s := exec.Statistics; s != nil {
		e.DataScannedBytes = aws.ToInt64(s.DataScannedInBytes)
	}

	return e
}

func (e *QueryFailedError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("athena query %s ended %s", e.QueryExecutionID, e.State)
	}

	return fmt.Sprintf("athena query %s ended %s: %s", e.QueryExecutionID, e.State, e.Reason)
}

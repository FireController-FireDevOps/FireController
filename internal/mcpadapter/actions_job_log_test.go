package mcpadapter

import "testing"

func TestActionsJobLogIntegerLexemesPreserveExactSelectors(t *testing.T) {
	for _, raw := range []string{
		`{"job_id":9007199254740993,"offset":20}`,
		`{"job_id":9007199254740993.0,"offset":2e1}`,
		`{"job_id":900719925474099300e-2,"offset":0.02e3}`,
	} {
		a, err := actionsJobLogArguments([]byte(raw))
		if err != nil || a.actionsJobLog.JobID != 9007199254740993 || a.actionsJobLog.Offset == nil || *a.actionsJobLog.Offset != 20 {
			t.Fatalf("%s selected %+v, err=%v", raw, a.actionsJobLog, err)
		}
	}
	a, err := actionsJobLogArguments([]byte(`{"job_id":9223372036854775807.00,"scan_from":0.0}`))
	if err != nil || a.actionsJobLog.JobID != 9223372036854775807 || a.actionsJobLog.ScanFrom == nil || *a.actionsJobLog.ScanFrom != 0 {
		t.Fatalf("max int64 selected %+v, err=%v", a.actionsJobLog, err)
	}
	// A zero coefficient needs no decimal expansion, even with a large exponent.
	zero, err := actionsJobLogArguments([]byte(`{"job_id":1,"offset":0e9999999999999}`))
	if err != nil || zero.actionsJobLog.Offset == nil || *zero.actionsJobLog.Offset != 0 {
		t.Fatalf("zero offset selected %+v, err=%v", zero.actionsJobLog, err)
	}
	for _, raw := range []string{
		`{"job_id":9223372036854775808}`, `{"job_id":10.000000000000000001}`,
		`{"job_id":1,"offset":1e9999999999999}`, `{"job_id":1,"offset":null}`,
		`{"job_id":1,"job_id":2}`, `{"job_id":1,"offset":0,"scan_from":0}`, `{"job_id":1,"other":0}`, `{}`,
	} {
		if _, err := actionsJobLogArguments([]byte(raw)); err == nil {
			t.Fatalf("invalid selector accepted: %s", raw)
		}
	}
}

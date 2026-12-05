package experiments

import "testing"

func TestReadPlanWithPostgreSQL18RowCounts(t *testing.T) {
	const document = `{"Plan":{"Actual Rows":42.00,"Actual Loops":1,"Plans":[{"Actual Rows":0.25}]},"Execution Time":1.25}`
	plan, rows, err := readPlan([]byte("[" + document + "]"))
	if err != nil {
		t.Fatal(err)
	}
	if rows != 42 || string(plan) != document {
		t.Fatalf("got %d rows and plan %s", rows, plan)
	}
}

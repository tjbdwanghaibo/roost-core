package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestPrintedFixtureReplaysIdenticallyAcrossWorkerCounts(t *testing.T) {
	var input, trace1, trace2, log bytes.Buffer
	if err := run(context.Background(), []string{"-print-input"}, nil, &input, &log); err != nil || !json.Valid(input.Bytes()) {
		t.Fatalf("print fixture: %v", err)
	}
	if err := run(context.Background(), []string{"-workers", "1", "-compare-workers", "4"}, nil, &trace1, &log); err != nil || !json.Valid(trace1.Bytes()) || !strings.Contains(log.String(), "identical traces: workers 1/4") {
		t.Fatalf("reference replay: %v %s", err, &log)
	}
	if err := run(context.Background(), []string{"-input", "-", "-workers", "2"}, &input, &trace2, &log); err != nil || !bytes.Equal(trace1.Bytes(), trace2.Bytes()) {
		t.Fatalf("explicit fixture vs bundled fixture: err=%v, equal=%v", err, bytes.Equal(trace1.Bytes(), trace2.Bytes()))
	}
}

// This checks the saved, reviewable result as a file as well as the default tape in code.
func TestSavedTraceIsReproducible(t *testing.T) {
	in, err := os.ReadFile("testdata/p0-input.json")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/p0-trace.json")
	if err != nil {
		t.Fatal(err)
	}
	var builtIn, out, log bytes.Buffer
	if err := run(context.Background(), []string{"-print-input"}, nil, &builtIn, &log); err != nil || !bytes.Equal(builtIn.Bytes(), in) {
		t.Fatalf("published input differs from default: %v", err)
	}
	if err := run(context.Background(), []string{"-input", "testdata/p0-input.json", "-workers", "4"}, nil, &out, &log); err != nil || !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("published complete output differs: %v", err)
	}
}

func TestInvalidReplayProducesNoPartialTrace(t *testing.T) {
	for _, tc := range []struct {
		args []string
		data string
	}{
		{[]string{"-workers", "0"}, ""}, {[]string{"-compare-workers", "33"}, ""}, {[]string{"-print-input", "-compare-workers", "2"}, ""},
		{[]string{"-input", "-"}, `{"not_in_reference_schema":1}`}, {[]string{"-input", "-"}, `{} {}`}, {[]string{"-input", "-"}, strings.Repeat(" ", 1<<20) + "{}"},
	} {
		var out, log bytes.Buffer
		if err := run(context.Background(), tc.args, strings.NewReader(tc.data), &out, &log); err == nil || out.Len() != 0 {
			t.Fatalf("bad input produced trace: %v err=%v", tc.args, err)
		}
	}
}

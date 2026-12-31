package incus

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestExecInputContext(t *testing.T) {
	fe := withFakeExec(t, fakeRun{stdout: "written\n"})
	out, err := ExecInputContext(context.Background(), "c1", 1000, map[string]string{"HOME": "/h"}, []byte("s3cret"), "sh", "-c", "x")
	if err != nil || string(out) != "written\n" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
	want := []string{"incus", "exec", "c1", "-T", "--user", "1000", "--cwd", "/", "--env", "HOME=/h", "--", "sh", "-c", "x"}
	if !reflect.DeepEqual(fe.Calls[0], want) {
		t.Errorf("argv = %q, want %q", fe.Calls[0], want)
	}
	if got := fe.Stdin(0); got != "s3cret" {
		t.Errorf("stdin = %q", got)
	}
}

func TestExecInputContext_FailureHidesStderr(t *testing.T) {
	withFakeExec(t, fakeRun{stderr: "parse error near s3cret", exit: 3})
	_, err := ExecInputContext(context.Background(), "c1", 1000, nil, []byte("s3cret"), "sh")
	var ee *ExecError
	if !errors.As(err, &ee) || ee.Code != 3 {
		t.Fatalf("err = %v, want ExecError code 3", err)
	}
	if strings.Contains(err.Error(), "s3cret") {
		t.Errorf("error leaks input: %v", err)
	}
}

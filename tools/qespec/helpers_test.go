package qespec

import (
	"testing"
	"time"
)

// --- Result/RunOpt surface coverage ---------------------------------------

func TestResultAccessors(t *testing.T) {
	r := Result{Stdout: "o", Stderr: "e", Code: 0}
	if !r.OK() || r.Failed() || r.Out() != "o" || r.Combined() != "oe" {
		t.Fatalf("accessors %+v", r)
	}
	r.Code = 2
	if r.OK() || !r.Failed() {
		t.Fatal("code 2 must fail")
	}
}

func TestRunOptFields(t *testing.T) {
	var c runCfg
	Stdin("hello")(&c)
	Env("A=1", "B=2")(&c)
	InDir("/tmp")(&c)
	Timeout(9 * time.Second)(&c)
	if c.stdin != "hello" || len(c.env) != 2 || c.dir != "/tmp" ||
		c.tmo != 9*time.Second {
		t.Fatalf("cfg %+v", c)
	}
}

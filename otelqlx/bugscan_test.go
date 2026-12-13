package otelqlx_test

import (
	"context"
	"testing"
	"time"

	"github.com/noobmaisfier/qlx/otelqlx"
)

func TestNewIgnoresNilOption(t *testing.T) {
	inst, err := otelqlx.New(nil)
	if err != nil || inst == nil {
		t.Fatalf("New(nil): inst=%v err=%v", inst, err)
	}
	var nilInst *otelqlx.Instrumentation
	nilInst.Observe(context.Background(), "SELECT 1", time.Millisecond, nil)
	(&otelqlx.Instrumentation{}).Observe(context.Background(), "SELECT 1", time.Millisecond, nil)
}

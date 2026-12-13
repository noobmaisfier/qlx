package otelqlx_test

import (
	"testing"

	"github.com/noobmaisfier/qlx/otelqlx"
)

func TestNewIgnoresNilOption(t *testing.T) {
	inst, err := otelqlx.New(nil)
	if err != nil || inst == nil {
		t.Fatalf("New(nil): inst=%v err=%v", inst, err)
	}
}

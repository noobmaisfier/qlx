package qvalidator_test

import (
	"sync"
	"testing"

	pv "github.com/go-playground/validator/v10"
	qval "github.com/noobmaisfier/qlx/qjson/validator"
)

func TestConcurrentSetMessageFuncAndValidate(t *testing.T) {
	type req struct {
		Email string `validate:"required"`
	}
	v := qval.New()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if j%2 == 0 {
					v.SetMessageFunc(func(fe pv.FieldError) string { return fe.Tag() })
				} else {
					v.SetMessageFunc(qval.DefaultMessage)
				}
				_ = v.Validate(req{})
			}
		}()
	}
	wg.Wait()

	var nilV *qval.Validator
	if got := nilV.SetMessageFunc(nil); got != nil {
		t.Fatalf("(*Validator)(nil).SetMessageFunc: want nil, got %v", got)
	}
	if got := nilV.Raw(); got != nil {
		t.Fatalf("(*Validator)(nil).Raw: want nil, got %v", got)
	}
}

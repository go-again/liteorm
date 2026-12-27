package liteorm

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

func TestErrorClassifiers(t *testing.T) {
	// Each helper matches its sentinel even when wrapped (the normalized error
	// dual-wraps sentinel + driver error), and rejects the others.
	cases := []struct {
		name string
		is   func(error) bool
		match,
		other error
	}{
		{"unique", IsUniqueViolation, ErrUnique, ErrForeignKey},
		{"fk", IsForeignKeyViolation, ErrForeignKey, ErrUnique},
		{"notnull", IsNotNullViolation, ErrNotNull, ErrCheck},
		{"check", IsCheckViolation, ErrCheck, ErrNotNull},
		{"exclusion", IsExclusionViolation, ErrExclusion, ErrUnique},
		{"notfound", IsNoRows, ErrNoRows, ErrUnique},
	}
	for _, c := range cases {
		wrapped := fmt.Errorf("create: %w: driver said no", c.match)
		if !c.is(c.match) || !c.is(wrapped) {
			t.Errorf("%s: helper should match its sentinel (direct and wrapped)", c.name)
		}
		if c.is(c.other) {
			t.Errorf("%s: helper matched the wrong sentinel", c.name)
		}
		if c.is(nil) {
			t.Errorf("%s: helper matched nil", c.name)
		}
	}
}

func TestIsRetryable(t *testing.T) {
	if !IsRetryable(ErrDeadlock) || !IsRetryable(fmt.Errorf("tx: %w", ErrSerialization)) {
		t.Error("IsRetryable should match deadlock and serialization (wrapped too)")
	}
	if !IsRetryable(ErrLockTimeout) || !IsRetryable(fmt.Errorf("tx: %w", ErrLockTimeout)) {
		t.Error("IsRetryable should match a lock wait timeout (wrapped too)")
	}
	if IsRetryable(ErrReadOnly) || IsRetryable(fmt.Errorf("tx: %w", ErrReadOnly)) {
		t.Error("IsRetryable should not match a read-only refusal: the write fails again")
	}
	if IsRetryable(ErrUnique) || IsRetryable(nil) {
		t.Error("IsRetryable should not match a non-transient error or nil")
	}
}

// reportedError is the error of a backend that says what constraint it is about.
type reportedError struct {
	error
	v Violation
}

func (e reportedError) Unwrap() error        { return e.error }
func (e reportedError) Violation() Violation { return e.v }

func TestViolationOf(t *testing.T) {
	want := Violation{Table: "users", Constraint: "users_email_key", Columns: []string{"email"}}
	reported := reportedError{fmt.Errorf("%w: duplicate key", ErrUnique), want}
	for _, err := range []error{
		reported,
		fmt.Errorf("create: %w", reported),
		fmt.Errorf("%w; the last attempt failed: %w", context.Canceled, reported),
		errors.Join(ErrTransactionLost, reported),
	} {
		if got, ok := ViolationOf(err); !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("%v: %+v, %v; want %+v", err, got, ok, want)
		}
	}
	for _, sentinel := range []error{ErrUnique, ErrForeignKey, ErrNotNull, ErrCheck, ErrExclusion} {
		if got, ok := ViolationOf(fmt.Errorf("create: %w", sentinel)); !ok || !reflect.DeepEqual(got, Violation{}) {
			t.Errorf("%v: %+v, %v; want a violation that says nothing", sentinel, got, ok)
		}
	}
	for _, err := range []error{nil, ErrNoRows, ErrDeadlock, errors.New("boom")} {
		if got, ok := ViolationOf(err); ok {
			t.Errorf("%v is no violation, got %+v", err, got)
		}
	}
}

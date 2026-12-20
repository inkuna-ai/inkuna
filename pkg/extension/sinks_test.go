package extension

import (
	"errors"
	"fmt"
	"testing"
)

func TestAPermanentRefusalIsKnownThroughWrapping(t *testing.T) {
	t.Parallel()
	cause := errors.New("record rejected: malformed")
	permanent := Permanent(cause)
	wrapped := fmt.Errorf("send to the archive: %w", permanent)
	if !IsPermanent(permanent) || !IsPermanent(wrapped) {
		t.Fatalf("IsPermanent(%v) = %v, IsPermanent(%v) = %v, want both true", permanent, IsPermanent(permanent), wrapped, IsPermanent(wrapped))
	}
	if !errors.Is(wrapped, cause) || permanent.Error() != cause.Error() {
		t.Fatalf("a permanent error hides its cause: %v", wrapped)
	}
	if IsPermanent(cause) || IsPermanent(nil) || Permanent(nil) != nil {
		t.Fatal("an error not from Permanent, or nil, is permanent")
	}
}

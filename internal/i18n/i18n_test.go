package i18n

import (
	"errors"
	"testing"

	"github.com/TheSlopMachine/lifecycle/text"
)

func TestCatalog(t *testing.T) {
	if err := text.Verify(Catalog); err != nil {
		t.Error(err)
	}
}

func TestTranslateAndFallback(t *testing.T) {
	defer text.Use(text.English)
	text.Use(text.Russian)
	if got := T("password.tooLong", 7); got != "пароль длиннее 7 байт" {
		t.Errorf("ru T = %q", got)
	}
	text.Use(text.English)
	if got := T("password.tooLong", 7); got != "password is longer than 7 bytes" {
		t.Errorf("en T = %q", got)
	}
	if got := T("no.such.key"); got != "no.such.key" {
		t.Errorf("missing key = %q, want the key", got)
	}
}

func TestWrapKeepsCause(t *testing.T) {
	cause := errors.New("boom")
	wrapped := Wrap(cause, "prompt.readPassword")
	if !errors.Is(wrapped, cause) || wrapped.Error() != "read password: boom" {
		t.Errorf("Wrap = %v", wrapped)
	}
}

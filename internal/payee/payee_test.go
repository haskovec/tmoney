package payee

import (
	"testing"

	"github.com/haskovec/tmoney/internal/types"
)

func TestMatchTypeScanValue(t *testing.T) {
	t.Run("Value returns string", func(t *testing.T) {
		mt := MatchTypeExact
		v, err := mt.Value()
		if err != nil {
			t.Errorf("Unexpected error: %v", err)
		}
		if v != "exact" {
			t.Errorf("Expected 'exact', got %v", v)
		}
	})

	t.Run("Scan from string", func(t *testing.T) {
		var mt MatchType
		err := mt.Scan("contains")
		if err != nil {
			t.Errorf("Unexpected error: %v", err)
		}
		if mt != MatchTypeContains {
			t.Errorf("Expected MatchTypeContains, got %q", mt)
		}
	})

	t.Run("Scan from bytes", func(t *testing.T) {
		var mt MatchType
		err := mt.Scan([]byte("starts_with"))
		if err != nil {
			t.Errorf("Unexpected error: %v", err)
		}
		if mt != MatchTypeStartsWith {
			t.Errorf("Expected MatchTypeStartsWith, got %q", mt)
		}
	})

	t.Run("Scan from nil", func(t *testing.T) {
		var mt MatchType
		err := mt.Scan(nil)
		if err != nil {
			t.Errorf("Unexpected error: %v", err)
		}
		if mt != "" {
			t.Errorf("Expected empty string, got %q", mt)
		}
	})

	t.Run("Scan from unsupported type returns error", func(t *testing.T) {
		var mt MatchType
		err := mt.Scan(123)
		if err == nil {
			t.Error("Expected error for unsupported type")
		}
	})
}

func TestNewPayee(t *testing.T) {
	t.Run("Creates payee with name", func(t *testing.T) {
		p := NewPayee("Amazon")

		if p.ID.IsNil() {
			t.Error("NewPayee should create non-nil ID")
		}
		if p.Name != "Amazon" {
			t.Errorf("Expected name 'Amazon', got %q", p.Name)
		}
		if p.DefaultCategoryID.Valid {
			t.Error("NewPayee should not set default category")
		}
		if p.Notes.Valid {
			t.Error("NewPayee should not set notes")
		}
		if p.CreatedAt.IsZero() {
			t.Error("NewPayee should set CreatedAt")
		}
		if p.UpdatedAt.IsZero() {
			t.Error("NewPayee should set UpdatedAt")
		}
	})
}

func TestPayeeValidation(t *testing.T) {
	validPayee := func() *Payee {
		return NewPayee("Test Payee")
	}

	t.Run("Valid payee passes validation", func(t *testing.T) {
		p := validPayee()
		errs := p.Validate()
		if errs.HasErrors() {
			t.Errorf("Valid payee should pass validation: %v", errs)
		}
	})

	t.Run("Empty name fails validation", func(t *testing.T) {
		p := validPayee()
		p.Name = ""
		errs := p.Validate()
		if !errs.HasErrors() {
			t.Error("Empty name should fail validation")
		}
	})

	t.Run("Whitespace-only name fails validation", func(t *testing.T) {
		p := validPayee()
		p.Name = "   "
		errs := p.Validate()
		if !errs.HasErrors() {
			t.Error("Whitespace-only name should fail validation")
		}
	})

	t.Run("Name exceeding max length fails validation", func(t *testing.T) {
		p := validPayee()
		p.Name = string(make([]byte, 256))
		errs := p.Validate()
		if !errs.HasErrors() {
			t.Error("Name exceeding 255 chars should fail validation")
		}
	})

	t.Run("Name at max length passes validation", func(t *testing.T) {
		p := validPayee()
		p.Name = string(make([]byte, 255))
		errs := p.Validate()
		if errs.HasErrors() {
			t.Errorf("Name at 255 chars should pass validation: %v", errs)
		}
	})

	t.Run("Notes exceeding max length fails validation", func(t *testing.T) {
		p := validPayee()
		p.Notes = types.NullableString{String: string(make([]byte, 2001)), Valid: true}
		errs := p.Validate()
		if !errs.HasErrors() {
			t.Error("Notes exceeding 2000 chars should fail validation")
		}
	})

	t.Run("Notes at max length passes validation", func(t *testing.T) {
		p := validPayee()
		p.Notes = types.NullableString{String: string(make([]byte, 2000)), Valid: true}
		errs := p.Validate()
		if errs.HasErrors() {
			t.Errorf("Notes at 2000 chars should pass validation: %v", errs)
		}
	})

	t.Run("Payee with category passes validation", func(t *testing.T) {
		categoryID := types.NewID()
		p := payeeWithCategory("Test", categoryID)
		errs := p.Validate()
		if errs.HasErrors() {
			t.Errorf("Payee with category should pass validation: %v", errs)
		}
	})

}

func TestAliasMatchesCaseInsensitive(t *testing.T) {
	payeeID := types.NewID()

	t.Run("Exact match ignores case", func(t *testing.T) {
		alias := testAlias(payeeID, "AMAZON.COM", MatchTypeExact)

		if !alias.MatchesCaseInsensitive("AMAZON.COM") {
			t.Error("Should match exact string")
		}
		if !alias.MatchesCaseInsensitive("amazon.com") {
			t.Error("Should match lowercase")
		}
		if !alias.MatchesCaseInsensitive("Amazon.Com") {
			t.Error("Should match mixed case")
		}
	})

	t.Run("Contains match ignores case", func(t *testing.T) {
		alias := testAlias(payeeID, "AMZN", MatchTypeContains)

		if !alias.MatchesCaseInsensitive("amzn*1234") {
			t.Error("Should match lowercase substring")
		}
		if !alias.MatchesCaseInsensitive("Amzn MKTP") {
			t.Error("Should match mixed case")
		}
	})

	t.Run("StartsWith match ignores case", func(t *testing.T) {
		alias := testAlias(payeeID, "KROGER", MatchTypeStartsWith)

		if !alias.MatchesCaseInsensitive("kroger #123") {
			t.Error("Should match lowercase prefix")
		}
		if !alias.MatchesCaseInsensitive("Kroger Fuel") {
			t.Error("Should match mixed case")
		}
	})

	t.Run("Regex match with case insensitive flag", func(t *testing.T) {
		alias := testAlias(payeeID, "^AMZN.*MKTP", MatchTypeRegex)

		if !alias.MatchesCaseInsensitive("amzn mktp us") {
			t.Error("Should match lowercase with (?i) flag")
		}
		if !alias.MatchesCaseInsensitive("Amzn*Mktp") {
			t.Error("Should match mixed case")
		}
	})

	t.Run("Invalid regex returns false for case insensitive", func(t *testing.T) {
		alias := testAlias(payeeID, "[invalid", MatchTypeRegex)
		if alias.MatchesCaseInsensitive("anything") {
			t.Error("Invalid regex should not match")
		}
	})
}

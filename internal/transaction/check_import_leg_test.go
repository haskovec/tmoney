package transaction

import (
	"reflect"
	"testing"

	"github.com/haskovec/tmoney/internal/types"
)

// TestService_CheckImportLeg_KeepsTheLeg checks that the check of a preview
// does not write the fields of the file into the row that the preview holds.
func TestService_CheckImportLeg_KeepsTheLeg(t *testing.T) {
	svc, accounts := createTestTransactionService(t)
	acct := createTestAccount(t, accounts, "Checking").ID
	leg := NewTransaction(acct, types.NewDate(2024, 6, 1), types.MustNewMoney("-10.00"))
	before := *leg
	file := NewTransaction(acct, leg.Date, leg.Amount)
	file.SetMemo("from the file")
	file.SetCheckNumber("12")
	file.SetStatus(StatusCleared)
	if err := svc.CheckImportLeg(t.Context(), leg, file); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*leg, before) {
		t.Errorf("the check changed the leg: %+v, before %+v", *leg, before)
	}
}

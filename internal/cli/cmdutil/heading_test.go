package cmdutil

import (
	"bytes"
	"testing"
)

func TestPrintHeading(t *testing.T) {
	for heading, want := range map[string]string{
		"ACCOUNT: Visa":    "ACCOUNT: Visa\n=============\n",
		"ACCOUNT: Épargne": "ACCOUNT: Épargne\n================\n",
		"ACCOUNT: 貯金":      "ACCOUNT: 貯金\n=============\n",
	} {
		var b bytes.Buffer
		PrintHeading(&b, heading)
		if b.String() != want {
			t.Errorf("got:\n%swant:\n%s", b.String(), want)
		}
	}
}

package cli

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// pflag takes the text between backquotes in a flag's usage as the name of
// the flag's value. A command quoted there made the help say
// "--status tmoney reconcile" and "--show-ids scheduled edit". One quoted word
// does the same, also on a bool flag, which takes no value. No flag here names
// its value this way, so no usage has a backquote.
func TestFlagUsageQuotesNoCommandAsValueName(t *testing.T) {
	flags := 0
	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		cmd.LocalFlags().VisitAll(func(f *pflag.Flag) {
			flags++
			if name, _ := pflag.UnquoteUsage(f); strings.Contains(f.Usage, "`") {
				t.Errorf("%s: the help shows --%s %s; remove the backquotes from its usage", cmd.CommandPath(), f.Name, name)
			}
		})
		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}
	walk(newRootCmd())
	if flags < 50 {
		t.Fatalf("the walk saw %d flags; it did not reach the commands", flags)
	}
}

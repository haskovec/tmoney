package cli

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// eachFlag calls fn for each flag of each command.
func eachFlag(fn func(cmd *cobra.Command, f *pflag.Flag)) {
	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		cmd.LocalFlags().VisitAll(func(f *pflag.Flag) { fn(cmd, f) })
		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}
	walk(newRootCmd())
}

// pflag takes the text between backquotes in a flag's usage as the name of
// the flag's value. A command quoted there made the help say
// "--status tmoney reconcile" and "--show-ids scheduled edit". One quoted word
// does the same, also on a bool flag, which takes no value. No flag here names
// its value this way, so no usage may have a backquote.
func TestFlagUsageHasNoBackquote(t *testing.T) {
	flags := 0
	eachFlag(func(cmd *cobra.Command, f *pflag.Flag) {
		flags++
		if strings.Contains(f.Usage, "`") {
			name, _ := pflag.UnquoteUsage(f)
			t.Errorf("%s: the help shows --%s %s; remove the backquotes from its usage", cmd.CommandPath(), f.Name, name)
		}
	})
	if flags < 50 {
		t.Fatalf("the walk saw %d flags; it did not reach the commands", flags)
	}
}

// A lot ID comes only from `investment portfolio --show-lots`, so the help of
// each --lot flag says so.
func TestLotFlagUsageSaysWhereToFindTheID(t *testing.T) {
	var cmds []string
	eachFlag(func(cmd *cobra.Command, f *pflag.Flag) {
		if f.Name != "lot" {
			return
		}
		cmds = append(cmds, cmd.Name())
		if !strings.Contains(f.Usage, "investment portfolio --show-lots") {
			t.Errorf("%s: the usage of --lot does not say where to find a lot ID: %s", cmd.CommandPath(), f.Usage)
		}
	})
	if len(cmds) != 5 {
		t.Errorf("commands with a --lot flag = %v, want 5", cmds)
	}
}

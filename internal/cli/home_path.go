package cli

import (
	"github.com/haskovec/tmoney/internal/db"
	"github.com/spf13/cobra"
)

// expandFileFlag expands a leading "~" in the persistent --file flag
// (db.ExpandHome), so that each command reads the path of the file that it
// opens. The root command runs it before every command, as the flag comes in.
// A shell expands an unquoted "~", but not "--file=~/x.tdb" or a quoted
// "~/x.tdb". Before, a command gave "~/x.tdb" to the os as it was: db backup
// and db restore looked for a folder "~" in the working folder, and the
// recent files of the config kept "~/x.tdb".
func expandFileFlag(cmd *cobra.Command) error {
	flag := cmd.Flags().Lookup("file")
	if flag == nil || flag.Value.String() == "" {
		return nil
	}
	path, err := db.ExpandHome(flag.Value.String())
	if err != nil {
		return err
	}
	return flag.Value.Set(path)
}

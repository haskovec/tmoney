package cmdutil

import (
	"fmt"
	"io"
	"strings"

	"charm.land/lipgloss/v2"
)

// PrintHeading prints heading and a line of "=" under it, as wide as the
// heading is on the terminal: a name can hold letters of more than one byte.
func PrintHeading(w io.Writer, heading string) {
	fmt.Fprintln(w, heading)
	fmt.Fprintln(w, strings.Repeat("=", lipgloss.Width(heading)))
}

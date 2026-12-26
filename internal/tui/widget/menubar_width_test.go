package widget

import (
	"strings"
	"testing"
	"testing/quick"

	"charm.land/lipgloss/v2"
)

// menuLabel is letters of one, two and three bytes, and wide ones, picked by
// the random bytes.
func menuLabel(picks []byte) string {
	letters := []rune("abcéüñ✓日本")
	var sb strings.Builder
	sb.WriteByte('x') // a label is not empty
	for _, p := range picks {
		sb.WriteRune(letters[int(p)%len(letters)])
	}
	return sb.String()
}

// The places that measure a label agree with what the bar and the dropdown
// draw, for labels with letters of more than one byte: a theme name is one.
func TestMenuBar_WidthsMatchTheRender_Property(t *testing.T) {
	property := func(first, second, item1, item2 []byte) bool {
		if len(first) > 12 {
			first = first[:12]
		}
		m := &MenuBar{menus: []Menu{
			{Label: menuLabel(first)},
			{Label: menuLabel(second), Items: []MenuItem{{Label: menuLabel(item1)}, {Label: menuLabel(item2)}}},
		}}
		m.ActivateMenu(1)
		styles := NewStyles()

		firstWidth := lipgloss.Width(" " + m.menus[0].Label + " ")
		barWidth := lipgloss.Width(m.Render(styles, 1))
		dropdown, offset := m.RenderDropdown(styles)
		col, width, _ := m.DropdownBounds()

		ok := offset == firstWidth && col == firstWidth
		for line := range strings.SplitSeq(dropdown, "\n") {
			ok = ok && lipgloss.Width(line) == width
		}
		ok = ok && width == max(lipgloss.Width(m.menus[1].Items[0].Label), lipgloss.Width(m.menus[1].Items[1].Label))+4
		return ok && m.HitTestBar(firstWidth-1) == 0 && m.HitTestBar(firstWidth) == 1 &&
			m.HitTestBar(barWidth-1) == 1 && m.HitTestBar(barWidth) == -1
	}
	if err := quick.Check(property, nil); err != nil {
		t.Error(err)
	}
}

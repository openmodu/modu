package modutui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

func bodyLines(marker, body string, contentWidth int, styleLine func(string) string) BlockRender {
	return wrappedBody(marker, body, contentWidth, styleLine, false)
}

func wrappedBody(marker, body string, width int, style func(string) string, markdown bool) BlockRender {
	var out BlockRender
	afterList := false
	for _, raw := range strings.Split(body, "\n") {
		prefix := ""
		if markdown {
			if i := strings.Index(raw, listMarker); i >= 0 {
				prefix, raw = raw[:i], raw[i+len(listMarker):]
				afterList = true
			} else if afterList && strings.TrimSpace(ansi.Strip(raw)) == "" {
				if len(out.Lines) > 0 && strings.TrimSpace(ansi.Strip(out.Lines[len(out.Lines)-1].Text)) == "" {
					continue
				}
			} else {
				afterList = false
			}
		}
		indent := ansi.StringWidth(prefix)
		lines := strings.Split(ansi.Wrap(raw, max(1, width-indent), ""), "\n")
		// Recover only whitespace consumed by wrapping. A URL split mid-word
		// must be joined without a space, and a hard newline stays a newline.
		rest := ""
		if len(lines) > 1 {
			rest = ansi.Strip(raw)
		}
		for i, line := range lines {
			gutter := 2
			lead := "  "
			if len(out.Lines) == 0 {
				lead = marker
			}
			sep := ""
			if i > 0 {
				prefix = strings.Repeat(" ", indent)
				gutter += indent
				sep = rest[:len(rest)-len(strings.TrimLeft(rest, " \t"))]
				rest = rest[len(sep):]
			}
			if len(lines) > 1 {
				rest = strings.TrimPrefix(rest, ansi.Strip(line))
				if markdown {
					rest = strings.TrimLeft(rest, markdownBreakSpace)
				}
			}
			if markdown {
				line = strings.ReplaceAll(line, markdownBreakSpace, "")
			}
			out.Lines = append(out.Lines, RenderedLine{Text: lead + prefix + style(line), Gutter: gutter, SoftWrap: i > 0, WrapSpace: sep})
		}
	}
	return out
}

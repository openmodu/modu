package modutui

import (
	"os"
	"strings"

	"github.com/charmbracelet/glamour"
	glamouransi "github.com/charmbracelet/glamour/ansi"
	glamourstyles "github.com/charmbracelet/glamour/styles"
	"github.com/charmbracelet/x/ansi"
)

const (
	listMarker         = "\u2063"
	markdownBreakSpace = "\u2009"
)

// markdownRenderer builds a glamour renderer with the document Margin zeroed, so
// finalized markdown sits flush against the left edge.
func markdownRenderer(width int) *glamour.TermRenderer {
	style := markdownStyleConfig()
	r, _ := glamour.NewTermRenderer(glamour.WithStyles(style), glamour.WithWordWrap(0))
	return r
}

func markdownStyleConfig() glamouransi.StyleConfig {
	style := glamourstyles.DarkStyleConfig
	if glamourStyle() == "light" {
		style = glamourstyles.LightStyleConfig
	}
	noMargin := uint(0)
	style.Document = glamouransi.StyleBlock{
		StylePrimitive: style.Document.StylePrimitive,
		Margin:         &noMargin,
	}
	style.Code = glamouransi.StyleBlock{}
	style.H2.Prefix, style.H3.Prefix, style.H4.Prefix = "", "", ""
	style.H5.Prefix, style.H6.Prefix = "", ""
	style.Item.BlockPrefix += listMarker
	style.Enumeration.BlockPrefix = ". " + listMarker
	return style
}

// markdownWithPlaintextFences prevents Chroma from guessing a programming
// language for unlabelled fenced code blocks. Auto-detection can misclassify
// prose diagrams (for example, "toolimage" as GDScript) and paint Chinese or
// tree-drawing characters with the theme's red Error-token background.
func markdownWithPlaintextFences(markdown string) string {
	var out strings.Builder
	var fence byte
	var fenceLen int

	for _, raw := range strings.SplitAfter(markdown, "\n") {
		line, ending := raw, ""
		if strings.HasSuffix(line, "\n") {
			line = strings.TrimSuffix(line, "\n")
			ending = "\n"
			if strings.HasSuffix(line, "\r") {
				line = strings.TrimSuffix(line, "\r")
				ending = "\r\n"
			}
		}

		indent := 0
		for indent < len(line) && indent < 4 && line[indent] == ' ' {
			indent++
		}
		if indent <= 3 && indent < len(line) && (line[indent] == '`' || line[indent] == '~') {
			marker := line[indent]
			count := 0
			for indent+count < len(line) && line[indent+count] == marker {
				count++
			}
			rest := line[indent+count:]
			if fence == 0 && count >= 3 && !(marker == '`' && strings.Contains(rest, "`")) {
				fence, fenceLen = marker, count
				if strings.TrimSpace(rest) == "" {
					line += "text"
				}
			} else if fence == marker && count >= fenceLen && strings.TrimSpace(rest) == "" {
				fence, fenceLen = 0, 0
			}
		}

		out.WriteString(line)
		out.WriteString(ending)
	}
	return out.String()
}

// Wrap after rendering so list indentation is included in the available
// width before splitting words, including in nested lists.
func wrapMarkdownLines(rendered string, width int) string {
	var out []string
	afterList := false
	for _, line := range strings.Split(rendered, "\n") {
		marker := strings.Index(line, listMarker)
		if marker < 0 {
			// Nested lists can emit one blank row per closing level.
			if afterList && strings.TrimSpace(ansi.Strip(line)) == "" {
				if out[len(out)-1] != "" {
					out = append(out, "")
				}
				continue
			}
			afterList = false
			out = append(out, ansi.Wrap(line, width, ""))
			continue
		}
		afterList = true
		prefix, body := line[:marker], line[marker+len(listMarker):]
		indent := ansi.StringWidth(prefix)
		wrapped := ansi.Wrap(body, max(1, width-indent), "")
		out = append(out, prefix+strings.ReplaceAll(wrapped, "\n", "\n"+strings.Repeat(" ", indent)))
	}
	return strings.Join(out, "\n")
}

// glamourStyle picks dark/light WITHOUT querying the terminal (no OSC leak).
func glamourStyle() string {
	if s := os.Getenv("TUIPOC_STYLE"); s == "light" || s == "dark" {
		return s
	}
	if fgbg := os.Getenv("COLORFGBG"); fgbg != "" {
		parts := strings.Split(fgbg, ";")
		if last := parts[len(parts)-1]; last == "7" || last == "15" {
			return "light"
		}
	}
	return "dark"
}

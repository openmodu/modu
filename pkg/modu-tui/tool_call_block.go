package modutui

import (
	"bytes"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/alecthomas/chroma/v2/quick"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

type ToolCallBlock struct {
	CollapsibleBlock
	Call       ToolCall
	Permission ToolPermissionState
}

func (b ToolCallBlock) Render(ctx RenderContext) BlockRender {
	permission := b.Permission
	if strings.TrimSpace(b.Call.Name) == "" && b.Call.Input == "" && b.Call.Output == "" && b.Call.Code == "" {
		block := b.CollapsibleBlock
		if permission != ToolPermissionUnknown {
			block.Summary += " · permission " + string(permission)
		}
		return block.Render(ctx)
	}

	summary := toolBlockSummary(b.Summary, b.Call)
	if permission != ToolPermissionUnknown {
		summary += " · permission " + string(permission)
	}

	out := BlockRender{}
	expanded := b.Expanded || b.Call.NoCollapse
	if !expanded {
		out.Add(toolExpandedLine(ctx.ContentWidth, toolSummaryIndent+summary), lipgloss.Width(toolSummaryIndent))
		return out
	}

	for _, line := range toolExpandedHeaderLines(ctx.ContentWidth, b.Call) {
		out.Add(line.Text, line.Gutter)
	}
	for _, line := range toolOutputLines(ctx, b.Call) {
		out.Add(toolExpandedLine(ctx.ContentWidth, line.Text), line.Gutter)
	}
	return out
}

func toolBlockSummary(summary string, call ToolCall) string {
	summary = strings.TrimSpace(summary)
	if summary == "" {
		summary = strings.TrimSpace(call.Summary)
	}
	if summary == "" {
		if call.NoCollapse {
			summary = toolDisplayName(call.Name)
		} else {
			summary = "Ran " + toolDisplayName(call.Name)
		}
	}
	var meta []string
	if call.BatchSize > 1 {
		meta = append(meta, fmt.Sprintf("parallel %d", call.BatchSize))
	}
	if call.Truncated && call.ArtifactID != "" {
		meta = append(meta, "artifact "+call.ArtifactID)
	}
	if len(meta) > 0 {
		summary += " · " + strings.Join(meta, " · ")
	}
	return summary
}

// toolSummaryIndent is the leading pad on a collapsed tool line. It is a
// visual gutter, so it is reported as one and stays out of copied text.
const toolSummaryIndent = "  "

// toolExpandedHeaderLines renders the invocation header of an expanded tool
// block. Each line carries the display width of its own decoration (the ●
// marker, or the "│" continuation prefix) as its gutter so selection and copy
// skip the decoration and yield just the invocation text.
func toolExpandedHeaderLines(width int, call ToolCall) []RenderedLine {
	width = max(1, width)
	// Use a text circle: terminals may render the record symbol as a colored
	// emoji, ignoring the marker's configured foreground color.
	markerText := "● "
	markerWidth := max(0, lipgloss.Width(markerText))
	continuation := toolHeaderContinuationPrefix()
	continuationWidth := lipgloss.Width(continuation)
	chunks := wrapToolHeader(toolInvocationLine(call), max(1, width-markerWidth), max(1, width-continuationWidth))
	if len(chunks) == 0 {
		chunks = []string{""}
	}
	lines := make([]RenderedLine, 0, len(chunks))
	marker := toolExpandedMarkerStyle.Render(markerText)
	lines = append(lines, RenderedLine{
		Text:   marker + fitLine(dimStyle.Render(chunks[0]), max(1, width-markerWidth)),
		Gutter: markerWidth,
	})
	for _, chunk := range chunks[1:] {
		lines = append(lines, RenderedLine{
			Text:   toolExpandedLine(width, continuation+chunk),
			Gutter: continuationWidth,
		})
	}
	return lines
}

func toolExpandedLine(width int, text string) string {
	return fitLine(dimStyle.Render(text), max(1, width))
}

func toolCodeLine(width int, text string) string {
	if ansi.StringWidth(text) == max(1, width) {
		return text
	}
	return fitLine(text, max(1, width))
}

func toolInvocationLine(call ToolCall) string {
	name := toolDisplayName(call.Name)
	input := strings.TrimSpace(call.Input)
	if input == "" {
		input = strings.TrimSpace(call.Detail)
	}
	if input == "" {
		return name
	}
	return name + "(" + input + ")"
}

func toolOutputLines(ctx RenderContext, call ToolCall) []RenderedLine {
	output := strings.TrimRight(toolDisplayOutput(call), "\n")
	var lines []RenderedLine
	if strings.TrimSpace(output) == "" {
		branch := toolOutputBranchPrefix()
		lines = append(lines, RenderedLine{Text: branch + "no content data", Gutter: lipgloss.Width(branch)})
	} else {
		lines = append(lines, wrappedToolOutputLines(ctx.ContentWidth, output)...)
	}

	codeIndent := toolOutputIndent()
	numberedCodeGutter := numberedToolCodeGutterWidth(call.Code)
	if numberedCodeGutter > 0 {
		codeIndent = toolNumberedCodeIndent()
	}
	codeCtx := ctx
	codeCtx.ContentWidth = max(1, ctx.ContentWidth-lipgloss.Width(codeIndent))
	for _, line := range toolCodeLines(codeCtx, call) {
		renderedCode := toolCodeLine(codeCtx.ContentWidth, line)
		if numberedCodeGutter > 0 && !strings.EqualFold(strings.TrimSpace(call.Language), "diff") {
			// A numbered full-file preview with a source language is a newly
			// created file. Paint the complete row as added while preserving
			// Chroma's foreground colors inside the green background.
			renderedCode = ansiBackground(renderedCode, "22")
		}
		gutter := 0
		if numberedCodeGutter > 0 {
			gutter = lipgloss.Width(codeIndent) + numberedCodeGutter
		} else if strings.EqualFold(strings.TrimSpace(call.Language), "diff") {
			// Diff rows put the +/- marker and optional line number before
			// source. Treat that whole display prefix as selection gutter so
			// copying an Update preview yields source text only.
			gutter = lipgloss.Width(codeIndent) + toolDiffCodeGutterWidth(line)
		}
		lines = append(lines, RenderedLine{
			Text:   codeIndent + renderedCode,
			Gutter: gutter,
		})
	}

	return lines
}

func toolDisplayOutput(call ToolCall) string {
	if strings.TrimSpace(call.ArtifactPath) == "" {
		return call.Output
	}
	if !call.ArtifactRead {
		return call.Output
	}
	if call.ArtifactErr == "" {
		return call.ArtifactText
	}
	output := strings.TrimRight(call.Output, "\n")
	if output != "" {
		output += "\n"
	}
	return output + "(failed to read artifact: " + call.ArtifactErr + ")"
}

func toolOutputBranchPrefix() string { return "  └ " }

func toolOutputIndent() string { return "    " }

func toolNumberedCodeIndent() string { return "    " }

func toolHeaderContinuationPrefix() string { return "  │ " }

// wrappedToolOutputLines lays out tool output under a "└" branch. Each line
// reports its own prefix width as gutter so selection and copy skip the tree
// drawing and yield the raw output text.
func wrappedToolOutputLines(width int, output string) []RenderedLine {
	width = max(1, width)
	branch := toolOutputBranchPrefix()
	indent := toolOutputIndent()
	branchWidth := lipgloss.Width(branch)
	indentWidth := lipgloss.Width(indent)
	branchContentWidth := max(1, width-branchWidth)
	indentContentWidth := max(1, width-indentWidth)

	var lines []RenderedLine
	first := true
	for _, raw := range strings.Split(output, "\n") {
		contentWidth := indentContentWidth
		if first {
			contentWidth = branchContentWidth
		}
		chunks := wrapDisplayText(raw, contentWidth)
		if len(chunks) == 0 {
			chunks = []string{""}
		}
		for i, chunk := range chunks {
			prefix := indent
			prefixWidth := indentWidth
			if first && i == 0 {
				prefix = branch
				prefixWidth = branchWidth
			}
			lines = append(lines, RenderedLine{Text: prefix + chunk, Gutter: prefixWidth})
		}
		first = false
	}
	return lines
}

func wrapToolHeader(text string, firstWidth, continuationWidth int) []string {
	firstWidth = max(1, firstWidth)
	continuationWidth = max(1, continuationWidth)
	var out []string
	width := firstWidth
	for _, raw := range strings.Split(text, "\n") {
		if raw == "" {
			out = append(out, "")
			width = continuationWidth
			continue
		}
		remaining := raw
		for remaining != "" {
			var chunk string
			chunk, remaining = takeDisplayPrefix(remaining, width)
			out = append(out, chunk)
			width = continuationWidth
		}
	}
	return out
}

func wrapDisplayText(text string, width int) []string {
	width = max(1, width)
	var out []string
	remaining := text
	for remaining != "" {
		var chunk string
		chunk, remaining = takeDisplayPrefix(remaining, width)
		out = append(out, chunk)
	}
	return out
}

func takeDisplayPrefix(text string, width int) (string, string) {
	width = max(1, width)
	var b strings.Builder
	used := 0
	for i, r := range text {
		rw := ansi.StringWidth(string(r))
		if b.Len() > 0 && used+rw > width {
			return b.String(), text[i:]
		}
		b.WriteRune(r)
		used += rw
		if used >= width {
			next := i + utf8.RuneLen(r)
			if next < len(text) {
				return b.String(), text[next:]
			}
			return b.String(), ""
		}
	}
	return b.String(), ""
}

func toolCodeLines(ctx RenderContext, call ToolCall) []string {
	code := strings.TrimRight(call.Code, "\n")
	if code == "" {
		return nil
	}
	lang := strings.TrimSpace(call.Language)
	if source, ok := splitNumberedToolCode(code); ok {
		// Existing-file writes are labelled as diff by the host. When there is
		// no actual diff (for example, an idempotent write), the preview falls
		// back to numbered full-file content and must use the file's language.
		if strings.EqualFold(lang, "diff") {
			lang = toolDiffSourceLanguage(call.Input)
		}
		return renderNumberedToolCode(ctx.ContentWidth, source, lang)
	}
	if strings.EqualFold(lang, "diff") {
		return toolDiffCodeLines(ctx.ContentWidth, code, call.Input)
	}
	fence := "```" + lang + "\n" + code + "\n```"
	body := fence
	if ctx.Markdown != nil {
		if out, err := ctx.Markdown.Render(fence); err == nil {
			body = strings.Trim(out, "\n")
		}
	}
	return strings.Split(body, "\n")
}

func numberedToolCodeGutterWidth(code string) int {
	source, ok := splitNumberedToolCode(strings.TrimRight(code, "\n"))
	if !ok {
		return 0
	}
	return len(fmt.Sprintf("%d", len(source))) + 2
}

// splitNumberedToolCode removes the gutter produced by numberedContent. The
// source must be separated before syntax highlighting; otherwise Chroma treats
// line numbers as source tokens and a multiline string can color subsequent
// gutters as string content.
func splitNumberedToolCode(code string) ([]string, bool) {
	if code == "" {
		return nil, false
	}
	lines := strings.Split(code, "\n")
	lineNumberWidth := len(fmt.Sprintf("%d", len(lines)))
	source := make([]string, 0, len(lines))
	for i, line := range lines {
		prefix := fmt.Sprintf("%*d  ", lineNumberWidth, i+1)
		if !strings.HasPrefix(line, prefix) {
			return nil, false
		}
		source = append(source, strings.TrimPrefix(line, prefix))
	}
	return source, true
}

func renderNumberedToolCode(width int, source []string, lang string) []string {
	width = max(1, width)
	if len(source) == 0 {
		return nil
	}
	lineNumberWidth := len(fmt.Sprintf("%d", len(source)))
	gutterWidth := lineNumberWidth + 2
	codeWidth := max(1, width-gutterWidth)

	highlighted := strings.Split(highlightCodeFragment(strings.Join(source, "\n"), lang), "\n")
	if len(highlighted) != len(source) {
		highlighted = source
	}

	var out []string
	for i, line := range highlighted {
		segments := strings.Split(ansi.Hardwrap(line, codeWidth, false), "\n")
		if len(segments) == 0 {
			segments = []string{""}
		}
		for segmentIndex, segment := range segments {
			gutter := strings.Repeat(" ", gutterWidth)
			if segmentIndex == 0 {
				gutter = fmt.Sprintf("%*d  ", lineNumberWidth, i+1)
			}
			out = append(out, dimStyle.Render(gutter)+segment)
		}
	}
	return out
}

func toolDiffCodeLines(width int, code, input string) []string {
	width = max(1, width)
	lang := toolDiffSourceLanguage(input)
	rawLines := strings.Split(strings.TrimRight(code, "\n"), "\n")
	out := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		out = append(out, renderToolDiffLine(width, line, lang)...)
	}
	return out
}

func renderToolDiffLine(width int, line, lang string) []string {
	switch {
	case strings.HasPrefix(line, "- ") && !strings.HasPrefix(line, "--- "):
		return wrapDiffSegments(highlightDiffCodeLine(line, lang), width, "52")
	case strings.HasPrefix(line, "+ ") && !strings.HasPrefix(line, "+++ "):
		return wrapDiffSegments(highlightDiffCodeLine(line, lang), width, "22")
	case strings.HasPrefix(line, "  "):
		return wrapDiffSegments(highlightDiffCodeLine(line, lang), width, "235")
	default:
		return wrapDiffSegments(dimStyle.Render(line), width, "")
	}
}

// wrapDiffSegments hard-wraps a single (possibly syntax-highlighted) diff line
// to width so long code wraps instead of being truncated, then pads each visual
// segment to the full width and paints the row background so wrapped
// continuations keep the same colored band. ansi.Hardwrap is ANSI- and
// wide-rune-aware, so it splits without corrupting the highlight escapes. An
// empty color skips the background (default/non-hunk lines).
func wrapDiffSegments(rendered string, width int, color string) []string {
	width = max(1, width)
	segments := strings.Split(ansi.Hardwrap(rendered, width, false), "\n")
	out := make([]string, 0, len(segments))
	for _, seg := range segments {
		fitted := fitLine(seg, width)
		if color != "" {
			fitted = ansiBackground(fitted, color)
		}
		out = append(out, fitted)
	}
	return out
}

func ansiBackground(line, color string) string {
	bg := "\x1b[48;5;" + color + "m"
	return bg + strings.ReplaceAll(line, "\x1b[0m", "\x1b[0m"+bg) + "\x1b[0m"
}

var toolDiffNumberedLineRE = regexp.MustCompile(`^([ +-]\s+\d+\s\s)(.*)$`)

func toolDiffCodeGutterWidth(line string) int {
	plain := ansi.Strip(line)
	if matches := toolDiffNumberedLineRE.FindStringSubmatch(plain); len(matches) == 3 {
		return ansi.StringWidth(matches[1])
	}
	if (strings.HasPrefix(plain, "- ") && !strings.HasPrefix(plain, "--- ")) ||
		(strings.HasPrefix(plain, "+ ") && !strings.HasPrefix(plain, "+++ ")) {
		return 2
	}
	return 0
}

func highlightDiffCodeLine(line, lang string) string {
	if strings.TrimSpace(lang) == "" {
		return line
	}
	matches := toolDiffNumberedLineRE.FindStringSubmatch(line)
	if len(matches) != 3 {
		return line
	}
	code := highlightCodeFragment(matches[2], lang)
	return matches[1] + code
}

func highlightCodeFragment(code, lang string) string {
	if strings.TrimSpace(code) == "" {
		return code
	}
	var buf bytes.Buffer
	if err := quick.Highlight(&buf, code, lang, "terminal256", "monokai"); err != nil {
		return code
	}
	return strings.TrimRight(buf.String(), "\n")
}

func toolDiffSourceLanguage(input string) string {
	input = strings.TrimSpace(input)
	if input == "" {
		return ""
	}
	if idx := strings.Index(input, " · "); idx >= 0 {
		input = input[:idx]
	}
	if idx := strings.Index(input, "\n"); idx >= 0 {
		input = input[:idx]
	}
	input = strings.Trim(input, `"'`)
	switch strings.ToLower(filepath.Ext(input)) {
	case ".go":
		return "go"
	case ".js", ".mjs", ".cjs":
		return "javascript"
	case ".ts", ".tsx":
		return "typescript"
	case ".jsx":
		return "jsx"
	case ".json":
		return "json"
	case ".md", ".markdown":
		return "markdown"
	case ".py":
		return "python"
	case ".sh", ".bash", ".zsh":
		return "bash"
	case ".yaml", ".yml":
		return "yaml"
	case ".html":
		return "html"
	case ".css":
		return "css"
	case ".sql":
		return "sql"
	default:
		return ""
	}
}

func toolDisplayName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "Tool"
	}
	if strings.EqualFold(name, "bash") {
		return "Bash"
	}
	r, size := utf8.DecodeRuneInString(name)
	if r == utf8.RuneError && size == 0 {
		return "Tool"
	}
	return string(unicode.ToUpper(r)) + name[size:]
}

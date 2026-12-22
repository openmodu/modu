package modutui

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

const (
	pasteTokenBase rune = 0xE000
	imageTokenBase rune = 0xF000
)

type inputPaste struct {
	Content string
	Label   string
}

type InputBlock struct {
	Value  string
	Cursor int
	Pastes []inputPaste
	Images []ImageAttachment
}

func (b *InputBlock) Len() int { return len([]rune(b.Value)) }

func (b *InputBlock) Reset() {
	b.Value = ""
	b.Cursor = 0
	b.Pastes = nil
	b.Images = nil
}

func (b *InputBlock) Insert(s string) {
	s = normalizeInputText(s)
	r, ins := []rune(b.Value), []rune(s)
	b.Cursor = clamp(b.Cursor, 0, len(r))
	if len(ins) > 0 {
		// Typing (or pasting text) right up against an image/paste token —
		// most commonly attaching an image and then immediately typing a
		// question about it — would otherwise run straight into the
		// token's expanded label with no separator.
		if b.Cursor > 0 && isInputToken(r[b.Cursor-1]) && !unicode.IsSpace(ins[0]) {
			ins = append([]rune{' '}, ins...)
		}
		if b.Cursor < len(r) && isInputToken(r[b.Cursor]) && !unicode.IsSpace(ins[len(ins)-1]) {
			ins = append(ins, ' ')
		}
	}
	out := make([]rune, 0, len(r)+len(ins))
	out = append(out, r[:b.Cursor]...)
	out = append(out, ins...)
	out = append(out, r[b.Cursor:]...)
	b.Value, b.Cursor = string(out), b.Cursor+len(ins)
}

// isInputToken reports whether r is an image or collapsed-paste placeholder
// rune (see pasteTokenBase/imageTokenBase) rather than ordinary text.
func isInputToken(r rune) bool {
	return (r >= pasteTokenBase && r < pasteTokenBase+0x1000) ||
		(r >= imageTokenBase && r < imageTokenBase+0x1000)
}

func (b *InputBlock) ReplaceBeforeCursor(removeRunes int, s string) {
	s = normalizeInputText(s)
	r, ins := []rune(b.Value), []rune(s)
	b.Cursor = clamp(b.Cursor, 0, len(r))
	start := clamp(b.Cursor-removeRunes, 0, b.Cursor)
	out := make([]rune, 0, len(r)-(b.Cursor-start)+len(ins))
	out = append(out, r[:start]...)
	out = append(out, ins...)
	out = append(out, r[b.Cursor:]...)
	b.Value, b.Cursor = string(out), start+len(ins)
}

func normalizeInputText(s string) string {
	return strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(s)
}

func (b *InputBlock) InsertPaste(content string) {
	if !shouldCollapsePaste(content) {
		b.Insert(content)
		return
	}
	idx := len(b.Pastes)
	b.Pastes = append(b.Pastes, inputPaste{
		Content: content,
		Label:   pasteLabel(content),
	})
	b.insertRune(pasteTokenBase + rune(idx))
}

func (b *InputBlock) InsertImage(image ImageAttachment) {
	idx := len(b.Images)
	image.Data = append([]byte(nil), image.Data...)
	b.Images = append(b.Images, image)
	b.insertRune(imageTokenBase + rune(idx))
}

// insertRune inserts a single rune at the cursor. For an image or
// collapsed-paste placeholder (see imageTokenBase/pasteTokenBase — the only
// other caller, InsertNewline, inserts a plain '\n' and needs none of this),
// it's padded with a space on either side where the adjacent character
// isn't already whitespace. Without this, pasting an image and immediately
// typing (or pasting mid-sentence) runs the token's expanded label straight
// into the surrounding text with no separator, e.g. "[Image #1]what's in this".
func (b *InputBlock) insertRune(r rune) {
	rs := []rune(b.Value)
	b.Cursor = clamp(b.Cursor, 0, len(rs))
	var tok []rune
	if isInputToken(r) && b.Cursor > 0 && !unicode.IsSpace(rs[b.Cursor-1]) {
		tok = append(tok, ' ')
	}
	tok = append(tok, r)
	cursorAfterToken := len(tok)
	if isInputToken(r) && b.Cursor < len(rs) && !unicode.IsSpace(rs[b.Cursor]) {
		tok = append(tok, ' ')
	}
	out := make([]rune, 0, len(rs)+len(tok))
	out = append(out, rs[:b.Cursor]...)
	out = append(out, tok...)
	out = append(out, rs[b.Cursor:]...)
	b.Cursor += cursorAfterToken
	b.Value = string(out)
}

func (b *InputBlock) MoveLeft()  { b.Cursor = max(0, b.Cursor-1) }
func (b *InputBlock) MoveRight() { b.Cursor = min(b.Len(), b.Cursor+1) }
func (b *InputBlock) MoveHome()  { b.Cursor = 0 }
func (b *InputBlock) MoveEnd()   { b.Cursor = b.Len() }

// InsertNewline inserts a literal newline at the cursor, the one way to enter a
// hard line break (ordinary text input strips newlines via normalizeInputText).
func (b *InputBlock) InsertNewline() { b.insertRune('\n') }

func (b *InputBlock) Backspace() {
	if b.Cursor == 0 {
		return
	}
	b.deleteRuneAt(b.Cursor - 1)
}

func (b *InputBlock) DeleteWordBackward() {
	if b.Cursor == 0 {
		return
	}
	r := []rune(b.Value)
	b.Cursor = clamp(b.Cursor, 0, len(r))
	start := b.Cursor
	for start > 0 && unicode.IsSpace(r[start-1]) {
		start--
	}
	if start > 0 && isInputWordRune(r[start-1]) {
		for start > 0 && isInputWordRune(r[start-1]) {
			start--
		}
	} else {
		for start > 0 && !unicode.IsSpace(r[start-1]) && !isInputWordRune(r[start-1]) {
			start--
		}
		for start > 0 && isInputWordRune(r[start-1]) {
			start--
		}
	}
	if start == b.Cursor {
		start--
	}
	b.Value = string(append(r[:start], r[b.Cursor:]...))
	b.Cursor = start
}

func isInputWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

func (b *InputBlock) DeleteForward() {
	r := []rune(b.Value)
	if b.Cursor >= len(r) {
		return
	}
	b.deleteRuneAt(b.Cursor)
}

func (b *InputBlock) deleteRuneAt(position int) {
	runes := []rune(b.Value)
	if position < 0 || position >= len(runes) {
		return
	}
	removed := runes[position]
	runes = append(runes[:position], runes[position+1:]...)
	if idx, ok := imageTokenIndex(removed, len(b.Images)); ok {
		b.Images = append(b.Images[:idx], b.Images[idx+1:]...)
		for i, r := range runes {
			if imageIdx, isImage := imageTokenIndex(r, len(b.Images)+1); isImage && imageIdx > idx {
				runes[i] = imageTokenBase + rune(imageIdx-1)
			}
		}
	}
	b.Value = string(runes)
	if position < b.Cursor {
		b.Cursor--
	}
}

func (b InputBlock) ExpandedValue() string {
	return b.expandTokens(b.Value)
}

// DisplayValue expands pasted text and renders image tokens as attachment
// labels. It is suitable for the transcript after a prompt is submitted.
func (b InputBlock) DisplayValue() string {
	return b.expandInputTokens(b.Value, func(p inputPaste) string {
		return p.Content
	}, func(idx int, _ ImageAttachment) string {
		return imageLabel(idx)
	})
}

// ImageAttachments returns only images whose tokens are still present in the
// input, in prompt order. Deleting a token therefore removes that attachment.
func (b InputBlock) ImageAttachments() []ImageAttachment {
	var images []ImageAttachment
	for _, r := range b.Value {
		if idx, ok := imageTokenIndex(r, len(b.Images)); ok {
			image := b.Images[idx]
			image.Data = append([]byte(nil), image.Data...)
			images = append(images, image)
		}
	}
	return images
}

type inputVisualLine struct {
	start int
	end   int
}

func (b InputBlock) VisualLineCount(width int) int {
	return len(b.visualLines(width))
}

func (b InputBlock) visualLines(width int) []inputVisualLine {
	prefix := youStyle.Render("❯ ")
	prefixWidth := lipgloss.Width(prefix)
	contentWidth := max(1, width-prefixWidth-1)
	runes := []rune(b.Value)
	var lines []inputVisualLine

	appendWrapped := func(start, end int) {
		if start >= end {
			lines = append(lines, inputVisualLine{start: start, end: end})
			return
		}
		for segStart := start; segStart < end; {
			segEnd := segStart
			segWidth := 0
			for segEnd < end {
				label := b.expandLabels(string(runes[segEnd : segEnd+1]))
				w := ansi.StringWidth(label)
				if segWidth > 0 && segWidth+w > contentWidth {
					break
				}
				segWidth += w
				segEnd++
				if segWidth >= contentWidth {
					break
				}
			}
			if segEnd == segStart {
				segEnd++
			}
			lines = append(lines, inputVisualLine{start: segStart, end: segEnd})
			segStart = segEnd
		}
	}

	lineStart := 0
	for i := 0; i <= len(runes); i++ {
		if i == len(runes) || runes[i] == '\n' {
			appendWrapped(lineStart, i)
			lineStart = i + 1
		}
	}
	if len(lines) == 0 {
		lines = append(lines, inputVisualLine{})
	}
	return lines
}

// Render lays the input out across up to maxRows visible rows, wrapping on both
// hard newlines and terminal width. The first visual line is prefixed with "❯ ";
// continuations are indented to align under it. It returns the rendered lines
// plus the cursor position as a (row, column) within those lines.
func (b InputBlock) Render(width, maxRows int) (lines []string, cursorRow, cursorX int) {
	return b.RenderSpelling(width, maxRows, nil)
}

// RenderSpelling renders the composer and decorates misspelled ranges without
// changing their width or the cursor's rune-based position.
func (b InputBlock) RenderSpelling(width, maxRows int, issues []SpellingIssue) (lines []string, cursorRow, cursorX int) {
	if maxRows < 1 {
		maxRows = 1
	}
	prefix := youStyle.Render("❯ ")
	const cont = "  "
	prefixWidth := lipgloss.Width(prefix)
	contentWidth := max(1, width-prefixWidth-1)

	runes := []rune(b.Value)
	caret := clamp(b.Cursor, 0, len(runes))
	visual := b.visualLines(width)

	caretRow := len(visual) - 1
	for idx, vl := range visual {
		if caret >= vl.start && caret <= vl.end {
			caretRow = idx
			break
		}
	}

	// Window of up to maxRows visual lines, scrolled to keep the caret visible.
	total := len(visual)
	start := 0
	if total > maxRows {
		start = clamp(caretRow-(maxRows-1), 0, total-maxRows)
	}
	end := min(total, start+maxRows)

	cursorRow = caretRow - start
	cursorX = prefixWidth

	for row := start; row < end; row++ {
		vl := visual[row]
		lineRunes := runes[vl.start:vl.end]
		pre := cont
		if row == 0 {
			pre = prefix
		}
		if row == caretRow {
			off := clamp(caret-vl.start, 0, len(lineRunes))
			before := b.expandLabels(string(lineRunes[:off]))
			after := b.expandLabels(string(lineRunes[off:]))
			beforeWidth := ansi.StringWidth(before)
			visible := b.renderSegment(runes, vl.start, vl.end, issues)
			cx := prefixWidth + beforeWidth
			if beforeWidth+ansi.StringWidth(after) > contentWidth {
				if beforeWidth >= contentWidth {
					visible = ansi.TruncateLeft(before, contentWidth, "")
					cx = prefixWidth + ansi.StringWidth(visible)
				} else {
					visible = before + ansi.Truncate(after, contentWidth-beforeWidth, "")
					cx = prefixWidth + beforeWidth
				}
			}
			cursorX = clamp(cx, 0, max(0, width-1))
			lines = append(lines, fitLine(pre+visible, width))
			continue
		}
		visible := b.renderSegment(runes, vl.start, vl.end, issues)
		if ansi.StringWidth(visible) > contentWidth {
			visible = ansi.Truncate(visible, contentWidth, "")
		}
		lines = append(lines, fitLine(pre+visible, width))
	}
	if len(lines) == 0 {
		lines = append(lines, fitLine(prefix, width))
	}
	return lines, cursorRow, cursorX
}

func (b InputBlock) renderSegment(all []rune, start, end int, issues []SpellingIssue) string {
	start = clamp(start, 0, len(all))
	end = clamp(end, start, len(all))
	cmdEnd := inputSlashCommandEnd(all)
	var out strings.Builder
	for pos := start; pos < end; {
		next := end
		style := 0
		if cmdEnd > pos {
			style = 1
			next = min(next, cmdEnd)
		} else {
			for _, issue := range issues {
				if issue.Start <= pos && pos < issue.End {
					style = 2
					next = min(next, issue.End)
					break
				}
				if issue.Start > pos {
					next = min(next, issue.Start)
				}
			}
		}
		if next <= pos {
			next = pos + 1
		}
		text := b.expandLabels(string(all[pos:next]))
		switch style {
		case 1:
			text = slashInputStyle.Render(text)
		case 2:
			text = redCurlyUnderline(text)
		}
		out.WriteString(text)
		pos = next
	}
	return out.String()
}

func redCurlyUnderline(text string) string {
	// Separate SGR sequences preserve a normal underline fallback when a
	// terminal does not understand the extended curly-underline form.
	return "\x1b[4m\x1b[4:3m\x1b[58;5;1m" + text + "\x1b[59m\x1b[24m"
}

func inputSlashCommandEnd(runes []rune) int {
	if len(runes) == 0 || runes[0] != '/' {
		return 0
	}
	for i, r := range runes {
		if unicode.IsSpace(r) || r == '\n' || r == '\r' || r == '\t' {
			return i
		}
	}
	return len(runes)
}

// inputAtTokenStart returns the rune index of '@' for the unbroken "@query"
// token containing the cursor, and the text typed after it. Unlike slash
// commands (only valid as the whole line), an "@" file mention can start
// anywhere, so this scans backward from the cursor rather than checking a
// fixed position: it stops at the first whitespace or existing token rune
// without finding '@' (cursor isn't in a token), and requires '@' itself be
// preceded by whitespace or start-of-input (so "email@domain" mid-word text
// doesn't trigger it). ok is false when the cursor isn't inside such a token.
func inputAtTokenStart(runes []rune, cursor int) (start int, query string, ok bool) {
	cursor = clamp(cursor, 0, len(runes))
	for i := cursor - 1; i >= 0; i-- {
		r := runes[i]
		if r == '@' {
			if i > 0 && !unicode.IsSpace(runes[i-1]) {
				return 0, "", false
			}
			return i, string(runes[i+1 : cursor]), true
		}
		if unicode.IsSpace(r) || isInputToken(r) {
			return 0, "", false
		}
	}
	return 0, "", false
}

func (b InputBlock) expandLabels(value string) string {
	return b.expandInputTokens(value, func(p inputPaste) string {
		return p.Label
	}, func(idx int, _ ImageAttachment) string {
		return imageLabel(idx)
	})
}

func (b InputBlock) expandTokens(value string) string {
	return b.expandInputTokens(value, func(p inputPaste) string {
		return p.Content
	}, func(_ int, _ ImageAttachment) string {
		return ""
	})
}

func (b InputBlock) expandInputTokens(value string, replacePaste func(inputPaste) string, replaceImage func(int, ImageAttachment) string) string {
	if len(b.Pastes) == 0 && len(b.Images) == 0 {
		return value
	}
	var out strings.Builder
	for _, r := range value {
		if idx, ok := pasteTokenIndex(r, len(b.Pastes)); ok {
			out.WriteString(replacePaste(b.Pastes[idx]))
			continue
		}
		if idx, ok := imageTokenIndex(r, len(b.Images)); ok {
			out.WriteString(replaceImage(idx, b.Images[idx]))
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

func pasteTokenIndex(r rune, total int) (int, bool) {
	idx := int(r - pasteTokenBase)
	if idx < 0 || idx >= total {
		return 0, false
	}
	return idx, true
}

func imageTokenIndex(r rune, total int) (int, bool) {
	idx := int(r - imageTokenBase)
	if idx < 0 || idx >= total {
		return 0, false
	}
	return idx, true
}

func imageLabel(idx int) string {
	return fmt.Sprintf("[Image #%d]", idx+1)
}

func shouldCollapsePaste(content string) bool {
	if utf8.RuneCountInString(content) >= 200 {
		return true
	}
	return pasteLineCount(content) >= 6
}

func pasteLabel(content string) string {
	lines := pasteLineCount(content)
	chars := utf8.RuneCountInString(content)
	if lines >= 2 {
		return fmt.Sprintf("[Pasted text %d lines]", lines)
	}
	return fmt.Sprintf("[Pasted text %d chars]", chars)
}

func pasteLineCount(content string) int {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.ReplaceAll(content, "\r", "\n")
	if content == "" {
		return 0
	}
	return strings.Count(content, "\n") + 1
}

// moveVisual keeps the display column across CJK text, tokens and soft wraps.
func (b *InputBlock) moveVisual(width, delta int) bool {
	lines := b.visualLines(width)
	row := 0
	for row+1 < len(lines) && b.Cursor > lines[row].end {
		row++
	}
	target := row + delta
	if target < 0 || target >= len(lines) {
		return false
	}
	r := []rune(b.Value)
	col := ansi.StringWidth(b.expandLabels(string(r[lines[row].start:b.Cursor])))
	dst := lines[target]
	pos := dst.start
	for pos < dst.end {
		col -= ansi.StringWidth(b.expandLabels(string(r[pos])))
		if col < 0 {
			break
		}
		pos++
	}
	// A shared soft-wrap boundary is rendered at the end of the prior row.
	if target > 0 && pos == lines[target-1].end && pos < dst.end {
		pos++
	}
	b.Cursor = pos
	return true
}

func (b *InputBlock) moveWord(delta int) {
	r := []rune(b.Value)
	if delta < 0 {
		for b.Cursor > 0 && !isInputWordRune(r[b.Cursor-1]) {
			b.Cursor--
		}
		for b.Cursor > 0 && isInputWordRune(r[b.Cursor-1]) {
			b.Cursor--
		}
	} else {
		for b.Cursor < len(r) && !isInputWordRune(r[b.Cursor]) {
			b.Cursor++
		}
		for b.Cursor < len(r) && isInputWordRune(r[b.Cursor]) {
			b.Cursor++
		}
	}
}

func (b *InputBlock) cutLine(backward bool) {
	r := []rune(b.Value)
	start, end := b.Cursor, b.Cursor
	if backward {
		for start > 0 && r[start-1] != '\n' {
			start--
		}
		if start == end && start > 0 {
			start--
		}
	} else {
		for end < len(r) && r[end] != '\n' {
			end++
		}
		if end == start && end < len(r) {
			end++
		}
	}
	b.Value = string(append(r[:start], r[end:]...))
	b.Cursor = start
}

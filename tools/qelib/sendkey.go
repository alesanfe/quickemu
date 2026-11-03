package qelib

// sendkeyMap maps a printable character to its QEMU monitor sendkey
// name. Letters and digits are derived in SendkeyName itself.
var sendkeyMap = map[rune]string{
	' ':  "spc",
	'\n': "ret",
	'\t': "tab",
	'.':  "dot",
	',':  "comma",
	'-':  "minus",
	'=':  "equal",
	'/':  "slash",
	':':  "shift-semicolon",
	';':  "semicolon",
	'\'': "apostrophe",
	'"':  "shift-apostrophe",
	'[':  "bracket_left",
	']':  "bracket_right",
	'\\': "backslash",
	'`':  "grave_accent",
	'!':  "shift-1",
	'@':  "shift-2",
	'#':  "shift-3",
	'$':  "shift-4",
	'%':  "shift-5",
	'^':  "shift-6",
	'&':  "shift-7",
	'*':  "shift-8",
	'(':  "shift-9",
	')':  "shift-0",
	'_':  "shift-minus",
	'+':  "shift-equal",
	'{':  "shift-bracket_left",
	'}':  "shift-bracket_right",
	'|':  "shift-backslash",
	'~':  "shift-grave_accent",
	'<':  "shift-comma",
	'>':  "shift-dot",
	'?':  "shift-slash",
}

// SendkeyName maps a printable character to its QEMU monitor
// sendkey name — "" when the char has no keymapping. Shared by
// quickemu-qmp --type-text and quickemu --type so both agree on
// the full keymap instead of each carrying a partial copy.
func SendkeyName(ch rune) string {
	if key, ok := sendkeyMap[ch]; ok {
		return key
	}
	if ch >= 'A' && ch <= 'Z' {
		return "shift-" + string(ch+32)
	}
	if ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' {
		return string(ch)
	}
	return ""
}

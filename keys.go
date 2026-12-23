package main

import (
	"strings"
	"unicode"
)

// Web::UIEvents::KeyModifier
const (
	modAlt = 1 << iota
	modCtrl
	modShift
	modSuper
	modKeypad
)

// The characters of a US keyboard, and the same keys with Shift.
const (
	plainKeys   = "`1234567890-=[]\\;',./"
	shiftedKeys = "~!@#$%^&*()_+{}|:\"<>?"
)

// Web::UIEvents::KeyCode
var symbolCodes = map[rune]uint8{
	' ': 0x20, ')': 0x60, '!': 0x61, '@': 0x62, '#': 0x63, '$': 0x64, '%': 0x65, '^': 0x66, '&': 0x67, '*': 0x68,
	'(': 0x69, '+': 0x6A, '-': 0x6B, '/': 0x6C, ',': 0x6D, '.': 0x6E, ':': 0x6F, '"': 0x7C, '\'': 0x7D, ';': 0x7F,
	'<': 0x80, '=': 0x81, '>': 0x82, '?': 0x83, '[': 0x84, ']': 0x85, '\\': 0x86, '_': 0x87, '{': 0x88, '}': 0x89,
	'|': 0x8A, '~': 0x8B, '`': 0x8C,
}

var namedKeys = map[string]keyEvent{
	"Enter": named(0x0D, '\n'), "Tab": named(0x09, '\t'), "Backspace": named(0x08, '\b'), "Escape": named(0x1B, 0x1b),
	"Delete": named(0x2E, 0x7f), "PageUp": named(0x21, 0), "PageDown": named(0x22, 0), "End": named(0x23, 0),
	"Home": named(0x24, 0), "Left": named(0x25, 0), "Up": named(0x26, 0), "Right": named(0x27, 0), "Down": named(0x28, 0),
}

func named(code uint8, char rune) keyEvent { return keyEvent{key: code, base: code, char: char} }

func codeOf(char rune) uint8 {
	upper := unicode.ToUpper(char)
	if upper >= 'A' && upper <= 'Z' || char >= '0' && char <= '9' {
		return uint8(upper)
	}
	return symbolCodes[char]
}

func keyFor(char rune) keyEvent {
	if char == '\n' {
		return namedKeys["Enter"]
	}
	k := keyEvent{key: codeOf(char), base: codeOf(char), char: char}
	if i := strings.IndexRune(shiftedKeys, char); i >= 0 {
		k.base, k.modifiers = codeOf(rune(plainKeys[i])), modShift
	}
	if unicode.IsUpper(char) {
		k.modifiers = modShift
	}
	return k
}

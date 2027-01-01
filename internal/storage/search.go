package storage

import (
	"encoding/json/v2"
	"strings"
)

// ContainsPattern returns the pattern that finds text anywhere in a value with
// ILIKE ... ESCAPE '!'.
func ContainsPattern(text string) string {
	return "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(text) + "%"
}

// SearchPatterns returns the patterns that find text in a benchmark's name and
// in its tags. Tags are searched as they are stored, in JSON, where a backslash
// starts an escape and two of them are one backslash. A query puts chr(1) in
// place of two, and so does the pattern: every backslash that is left starts an
// escape, and no match begins in the middle of one. JSON never has a chr(1) of
// its own. Without text SearchPatterns returns nil.
func SearchPatterns(text *string) (name, tags *string) {
	if text == nil {
		return nil, nil
	}
	quoted, err := json.Marshal(*text)
	if err != nil {
		quoted = []byte(`"` + *text + `"`) // Not UTF-8, so no stored tag has it.
	}
	stored := strings.ReplaceAll(string(quoted[1:len(quoted)-1]), `\\`, "\x01")
	return new(ContainsPattern(*text)), new(ContainsPattern(stored))
}

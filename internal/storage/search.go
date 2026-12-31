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
// in its tags. Tags are searched as they are stored, in JSON, which writes
// quotes and backslashes with a backslash before them. Without text it returns nil.
func SearchPatterns(text *string) (name, tags *string) {
	if text == nil {
		return nil, nil
	}
	quoted, err := json.Marshal(*text)
	if err != nil {
		quoted = []byte(`"` + *text + `"`) // Not UTF-8, so no stored tag has it.
	}
	return new(ContainsPattern(*text)), new(ContainsPattern(string(quoted[1 : len(quoted)-1])))
}

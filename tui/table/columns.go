package table

import (
	"slices"
	"strings"

	"github.com/loderunner/logi/ingest"
)

// Candidate fields for the leading default columns, by priority. A field
// matches without regard to case.
var (
	levelFields = []string{
		"level", "lvl", "severity", "loglevel", "log_level", "levelname",
	}
	messageFields = []string{"msg", "message", "text", "log", "event"}
)

// defaultColumns returns the fields shown as columns after the timestamp: the
// level field and the message field, when found among fields, then every
// other field in order of appearance. The raw line isn't a column, because the
// table shows it across a row with no value in any column. Neither is
// timeField, the field the timestamp came from, which would repeat the first
// column. When no other field is known, the raw line is the only column.
func defaultColumns(fields []string, timeField string) []string {
	fields = slices.DeleteFunc(slices.Clone(fields), func(field string) bool {
		return field == ingest.RawField ||
			(timeField != "" && field == timeField)
	})
	if len(fields) == 0 {
		return []string{ingest.RawField}
	}

	var columns []string

	if level, ok := findField(fields, levelFields); ok {
		columns = append(columns, level)
	}

	if message, ok := findField(fields, messageFields); ok {
		columns = append(columns, message)
	}

	for _, field := range fields {
		if !slices.Contains(columns, field) {
			columns = append(columns, field)
		}
	}

	return columns
}

// messageIndex returns the index in columns of the message field, or
// noColumn.
func messageIndex(columns []string) int {
	return columnIndex(columns, messageFields)
}

// levelIndex returns the index in columns of the level field, or noColumn.
func levelIndex(columns []string) int {
	return columnIndex(columns, levelFields)
}

// columnIndex returns the index in columns of the field that matches the
// earliest candidate, or noColumn.
func columnIndex(columns, candidates []string) int {
	field, ok := findField(columns, candidates)
	if !ok {
		return noColumn
	}

	return slices.Index(columns, field)
}

// findField returns the field in fields that matches the earliest candidate.
// When several fields match one candidate, such as "Level" and "level", it
// returns the one that appeared first.
func findField(fields, candidates []string) (string, bool) {
	for _, candidate := range candidates {
		for _, field := range fields {
			if strings.EqualFold(field, candidate) {
				return field, true
			}
		}
	}

	return "", false
}

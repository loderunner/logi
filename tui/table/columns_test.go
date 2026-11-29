package table

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDefaultColumns(t *testing.T) {
	tests := []struct {
		name   string
		fields []string
		want   []string
	}{
		{"no fields", nil, []string{"_raw"}},
		{"only the raw line known", []string{"_raw"}, []string{"_raw"}},
		{"no level or message", []string{"a", "b"}, []string{"a", "b"}},
		{
			"the raw line isn't a column next to other fields",
			[]string{"_raw", "level", "a", "msg"},
			[]string{"level", "msg", "a"},
		},
		{
			"level and message",
			[]string{"level", "msg"},
			[]string{"level", "msg"},
		},
		{
			"level comes first whatever the order of appearance",
			[]string{"msg", "level"},
			[]string{"level", "msg"},
		},
		{"only a level", []string{"a", "lvl"}, []string{"lvl", "a"}},
		{
			"only a message",
			[]string{"a", "message"},
			[]string{"message", "a"},
		},
		{
			"other fields follow in order of appearance",
			[]string{"a", "msg", "b", "level", "c"},
			[]string{"level", "msg", "a", "b", "c"},
		},
		{
			"matches without regard to case, and keeps the field's case",
			[]string{"Level", "MSG"},
			[]string{"Level", "MSG"},
		},
		{
			"a higher priority candidate wins over an earlier field",
			[]string{"lvl", "severity", "level", "text", "msg"},
			[]string{"level", "msg", "lvl", "severity", "text"},
		},
		{
			"the first of fields that differ by case leads",
			[]string{"LEVEL", "level"},
			[]string{"LEVEL", "level"},
		},
		{
			"every candidate is recognized",
			[]string{"levelname", "event"},
			[]string{"levelname", "event"},
		},
		{
			"a dotted field doesn't match",
			[]string{"log.level", "http.msg"},
			[]string{"log.level", "http.msg"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, defaultColumns(tt.fields, ""))
		})
	}
}

func TestDefaultColumnsTimeField(t *testing.T) {
	t.Run("leaves out the time field", func(t *testing.T) {
		require.Equal(
			t,
			[]string{"level", "msg", "a"},
			defaultColumns([]string{"time", "level", "a", "msg"}, "time"),
		)
	})

	t.Run(
		"leaves out only the field that is the time field",
		func(t *testing.T) {
			require.Equal(
				t,
				[]string{"ts", "Time"},
				defaultColumns([]string{"ts", "time", "Time"}, "time"),
			)
		},
	)

	t.Run(
		"keeps every field until the time field is known",
		func(t *testing.T) {
			require.Equal(
				t,
				[]string{"time", "a"},
				defaultColumns([]string{"time", "a"}, ""),
			)
		},
	)

	t.Run("does not mistake an empty field for the absent time field",
		func(t *testing.T) {
			require.Equal(
				t,
				[]string{"", "a"},
				defaultColumns([]string{"", "a"}, ""),
			)
		},
	)

	t.Run("shows the raw line when only the time field is known",
		func(t *testing.T) {
			require.Equal(
				t,
				[]string{"_raw"},
				defaultColumns([]string{"time"}, "time"),
			)
			require.Equal(
				t,
				[]string{"_raw"},
				defaultColumns([]string{"_raw", "time"}, "time"),
			)
		},
	)
}

func TestLevelIndex(t *testing.T) {
	require.Equal(t, 0, levelIndex([]string{"level", "msg", "a"}))
	require.Equal(t, 1, levelIndex([]string{"msg", "Severity"}))
	require.Equal(t, -1, levelIndex([]string{"_raw"}))
	require.Equal(t, -1, levelIndex(nil))
}

func TestMessageIndex(t *testing.T) {
	require.Equal(t, 1, messageIndex([]string{"level", "msg", "a"}))
	require.Equal(t, 0, messageIndex([]string{"Message"}))
	require.Equal(t, -1, messageIndex([]string{"_raw"}))
	require.Equal(t, -1, messageIndex(nil))
}

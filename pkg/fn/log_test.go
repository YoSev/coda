package fn

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestLineWriter(t *testing.T) {
	var got []string
	ctx := WithLogger(context.Background(), func(level LogLevel, msg string) { got = append(got, string(level)+" "+msg) })
	w := NewLineWriter(ctx, LogInfo, "> ")
	_, _ = w.Write([]byte("one\ntw"))
	_, _ = w.Write([]byte("o\r\n\n   \nthree"))
	_ = w.Close()
	if fmt.Sprint(got) != "[info > one info > two info > three]" {
		t.Errorf("lines %q", got)
	}

	got = nil
	w = NewLineWriter(ctx, LogDebug, "")
	_, _ = w.Write([]byte(strings.Repeat("x", maxLogLineSize+10) + "\n"))
	_, _ = w.Write([]byte(strings.Repeat("y\n", maxLogLines+5)))
	_ = w.Close()
	if len(got) != maxLogLines+1 || len(got[0]) != len("debug ")+maxLogLineSize || got[len(got)-1] != "warn 6 more lines not logged" {
		t.Errorf("%d lines, first %d bytes, last %q", len(got), len(got[0]), got[len(got)-1])
	}

	Log(context.Background(), LogInfo, "no logger: nothing happens")
}

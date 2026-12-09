package cli

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/havnr/havnr-cli/internal/ssh"
)

type keystrokeReader struct {
	chunks [][]byte
}

func (k *keystrokeReader) Read(p []byte) (int, error) {
	if len(k.chunks) == 0 {
		return 0, io.EOF
	}
	cur := k.chunks[0]
	n := copy(p, cur)
	if n < len(cur) {
		k.chunks[0] = cur[n:]
	} else {
		k.chunks = k.chunks[1:]
	}
	return n, nil
}

func TestBuildAndFilterHostChoices(t *testing.T) {
	host := "198.51.100.10"
	user := "deploy"
	port := 2222
	choices := BuildHostChoices([]ssh.SshHostEntry{
		{Alias: "prod-eu", Hostname: &host, User: &user, Port: &port},
		{Alias: "staging-us"},
	})

	if len(choices) != 2 || choices[0].Detail != "deploy@198.51.100.10 · port 2222" {
		t.Fatalf("unexpected choices: %+v", choices)
	}
	filtered := filterChoices(choices, "2222")
	if len(filtered) != 1 || filtered[0].SSHTarget != "prod-eu" {
		t.Fatalf("unexpected filtered choices: %+v", filtered)
	}
}

func TestPickHostRawAndLineFallback(t *testing.T) {
	choices := []HostChoice{
		{SSHTarget: "alpha", Detail: "root@10.0.0.1"},
		{SSHTarget: "bravo", Detail: "root@10.0.0.2"},
		{SSHTarget: "charlie", Detail: "root@10.0.0.3"},
	}

	// 1. Arrow down twice (CSI + application cursor mode) then up once -> bravo
	var out bytes.Buffer
	got, err := pickHostRaw(choices, &keystrokeReader{chunks: [][]byte{
		[]byte("\x1b[B"),
		[]byte("\x1bOB"),
		[]byte("\x1bOA"),
		[]byte("\r"),
	}}, &out)
	if err != nil || got.SSHTarget != "bravo" {
		t.Fatalf("arrow navigation: got=%+v err=%v", got, err)
	}

	// 2. Type filter, Ctrl+U clear, type custom user@host + backspace + Enter
	out.Reset()
	got, err = pickHostRaw(choices, &keystrokeReader{chunks: [][]byte{
		[]byte("char"),
		{21}, // Ctrl+U
		[]byte("root@example.comx"),
		{127}, // Backspace
		[]byte("\n"),
	}}, &out)
	if err != nil || got.SSHTarget != "root@example.com" {
		t.Fatalf("filter + custom target: got=%+v err=%v", got, err)
	}

	// 3. Esc aborts cleanly
	out.Reset()
	if _, err := pickHostRaw(choices, &keystrokeReader{chunks: [][]byte{{27}}}, &out); !errors.Is(err, ErrAborted) {
		t.Fatalf("expected ErrAborted on Esc, got %v", err)
	}

	// 4. Line fallback selects numbered item
	out.Reset()
	got, err = pickHostLineFallback(choices, strings.NewReader("2\n"), &out)
	if err != nil || got.SSHTarget != "bravo" {
		t.Fatalf("line fallback: got=%+v err=%v", got, err)
	}
}

func TestConfirm(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(w, "\n")
	_ = w.Close()
	defer r.Close()

	var out bytes.Buffer
	ok, err := Confirm("Proceed?", true, r, &out)
	if err != nil || !ok {
		t.Fatalf("Confirm empty enter with defaultYes=true: ok=%v err=%v", ok, err)
	}
}

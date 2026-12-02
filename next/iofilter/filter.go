package iofilter

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

type Filter struct {
	Stdout io.Writer
	Stderr io.Writer
	out    *stream
	errOut *stream
}

func New(stdout, stderr io.Writer, args []string) *Filter {
	limit, err := strconv.Atoi(os.Getenv("FEISHU_NEXT_MAX_BYTES"))
	if err != nil || limit < 0 {
		limit = 65536
	}
	help := len(args) == 0 || args[0] == "help" || slices.Contains(args, "--help") || slices.Contains(args, "-h")
	out := &stream{dest: stdout, help: help, limit: limit}
	var domain, command string
	for index := 0; index < len(args) && command == ""; index++ {
		switch arg := args[index]; {
		case arg == "--profile":
			index++
		case strings.HasPrefix(arg, "-"):
			continue
		case domain == "":
			domain = arg
		default:
			command = arg
		}
	}
	out.sheets = domain == "sheets"
	out.compactSheets = out.sheets && command != "+cond-format-result-get"
	out.batch = command == "+batch"
	errOut := &stream{dest: stderr, stderr: true}
	filter := &Filter{Stdout: out, Stderr: errOut, out: out, errOut: errOut}
	for index, arg := range args {
		flag, value, assigned := strings.Cut(arg, "=")
		if !assigned && index+1 < len(args) {
			value = args[index+1]
		}
		if flag == "--jq" || strings.HasPrefix(arg, "-q") || flag == "--format" && value != "json" ||
			(flag == "--output" || flag == "-o") && value == "-" || arg == "-o-" {
			filter.Stdout = stdout
		}
		if flag == "--include" {
			includes := strings.Split(value, ",")
			if slices.Contains(includes, "style") || slices.Contains(includes, "conditional_format") {
				out.compactSheets = false
			}
		}
		if arg == "+subscribe" || (arg == "event" && (slices.Contains(args[index+1:], "consume") || slices.Contains(args[index+1:], "_bus"))) {
			filter.Stdout, filter.Stderr = stdout, stderr
			break
		}
	}
	return filter
}

func (f *Filter) Close() error {
	return errors.Join(f.out.flush(), f.errOut.flush())
}

type stream struct {
	mu            sync.Mutex
	dest          io.Writer
	buf           bytes.Buffer
	direct        bool
	help          bool
	stderr        bool
	limit         int
	compactSheets bool
	sheets        bool
	batch         bool
}

func (s *stream) Write(data []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.direct && s.buf.Len() == 0 && !s.help {
		start := bytes.TrimSpace(data)
		if len(start) > 0 {
			s.direct = strings.IndexByte(`{["-0123456789tfn`, start[0]) < 0
			if s.stderr {
				s.direct = start[0] != '{'
			}
		}
	}
	if s.direct {
		return s.dest.Write(data)
	}
	return s.buf.Write(data)
}

func (s *stream) flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.buf.Len() == 0 {
		return nil
	}
	raw := s.buf.Bytes()
	defer s.buf.Reset()
	data := raw
	if compact, ok := s.compactJSON(raw); ok {
		data = append(compact, '\n')
		if !s.stderr && s.limit > 0 && len(data) > s.limit {
			if envelope, err := spill(data, s.limit); err == nil {
				data = envelope
			}
		}
	} else if s.help {
		data = compactHelp(raw)
	}
	_, err := s.dest.Write(data)
	return err
}

func spill(data []byte, limit int) ([]byte, error) {
	const dir = ".lark-next-out"
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return nil, fmt.Errorf("unsafe spill directory %s", dir)
	}
	path := filepath.Join(dir, fmt.Sprintf("%x.json", sha256.Sum256(data)))
	file, err := os.CreateTemp(dir, ".partial-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return nil, err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return nil, err
	}
	status := struct {
		OK *bool `json:"ok"`
	}{}
	_ = json.Unmarshal(data, &status)
	envelope := map[string]any{
		"ok": status.OK == nil || *status.OK, "_truncated": true, "_full_output_file": filepath.ToSlash(path),
		"_full_bytes": len(data), "_hint": "Read specific slices from _full_output_file or re-run with --jq",
		"preview": "",
	}
	available := max(0, limit-len(encode(envelope))-1)
	size := min(3000, available)
	for size > 0 {
		for !utf8.RuneStart(data[size]) {
			size--
		}
		preview := string(data[:size])
		excess := len(encode(preview)) - 2 - available
		if excess <= 0 {
			envelope["preview"] = preview
			break
		}
		size = max(0, size-excess)
	}
	return append(encode(envelope), '\n'), nil
}

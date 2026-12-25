// Command check-public reviews the Git index or commit history without reading worktree files.
package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

type blob struct {
	number int
	oid    string
}

type audit struct {
	out      io.Writer
	count    int
	found    bool
	commit   int
	examples map[int]string
}

// Filenames and Git diagnostics can contain the same secrets as file contents.
// Use the 1-based position in git ls-files --stage -z --full-name -- :/ instead.
func (a *audit) report(number, line int, reason string) {
	a.found = true
	scope := "暂存"
	if a.commit != 0 {
		scope = fmt.Sprintf("提交 %d ", a.commit)
		if number == 0 {
			fmt.Fprintf(a.out, "提交 %d 说明第 %d 行%s\n", a.commit, line, reason)
			return
		}
	}
	if line > 0 {
		fmt.Fprintf(a.out, "%s条目 %d 第 %d 行%s\n", scope, number, line, reason)
	} else {
		fmt.Fprintf(a.out, "%s条目 %d %s\n", scope, number, reason)
	}
}

func git(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1")
	return cmd
}

var (
	indexHeader = regexp.MustCompile(`^([0-7]{6}) ([0-9a-f]{40}|[0-9a-f]{64}) ([0-3])$`)
	incomplete  = errors.New("未能完整读取 Git 对象")
)

func (a *audit) entries(list []byte) ([]blob, error) {
	if len(list) == 0 || list[len(list)-1] != 0 {
		return nil, incomplete
	}
	var blobs []blob
	for record := range bytes.SplitSeq(list[:len(list)-1], []byte{0}) {
		head, path, ok := bytes.Cut(record, []byte{'\t'})
		fields := indexHeader.FindSubmatch(head)
		if !ok || len(path) == 0 || fields == nil {
			return nil, incomplete
		}
		a.count++
		mode := string(fields[1])
		if string(fields[3]) != "0" || mode != "100644" && mode != "100755" {
			a.report(a.count, 0, "请检查冲突、符号链接或子模块")
			continue
		}
		if privatePath(string(path)) {
			a.report(a.count, 0, "疑似运行配置、凭据、备份或不安全的路径")
		}
		if name := string(path); name == "config.example.json" || name == "native/desktop.example.json" {
			if a.examples == nil {
				a.examples = make(map[int]string)
			}
			a.examples[a.count] = name
		}
		blobs = append(blobs, blob{a.count, string(fields[2])})
	}
	return blobs, nil
}

func (a *audit) check(dir string) error {
	list, err := git(dir, "ls-files", "--stage", "-z", "--full-name", "--", ":/").Output()
	if err != nil {
		return incomplete
	}
	return a.checkTree(dir, list)
}

func (a *audit) checkTree(dir string, list []byte) error {
	a.count, a.examples = 0, nil
	blobs, err := a.entries(list)
	if err != nil || len(blobs) == 0 {
		return incomplete
	}

	// One process, one ordered stream. os/exec feeds stdin concurrently so a
	// full request pipe cannot block reading a large response.
	var requests bytes.Buffer
	for _, b := range blobs {
		fmt.Fprintln(&requests, b.oid)
	}
	cmd := git(dir, "cat-file", "--batch")
	cmd.Stdin = &requests
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return incomplete
	}
	err = a.readBatch(bufio.NewReader(out), blobs)
	if err != nil {
		_ = cmd.Process.Kill()
	}
	if cmd.Wait() != nil || err != nil {
		return incomplete
	}
	return nil
}

func (a *audit) readBatch(r *bufio.Reader, blobs []blob) error {
	for _, b := range blobs {
		// Verify the returned object, type, exact byte count and LF framing.
		header, err := r.ReadSlice('\n')
		fields := strings.Fields(string(header))
		if err != nil || len(fields) != 3 || fields[0] != b.oid || fields[1] != "blob" {
			return incomplete
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || size < 0 {
			return incomplete
		}
		data := &io.LimitedReader{R: r, N: size}
		var input io.Reader = data
		var template bytes.Buffer
		if name := a.examples[b.number]; name != "" {
			if size > 64<<10 {
				return incomplete
			}
			input = io.TeeReader(data, &template)
		}
		if err := a.scan(b.number, input); err != nil || data.N != 0 {
			return incomplete
		}
		if name := a.examples[b.number]; name != "" && !publicExample(name, template.Bytes()) {
			a.report(b.number, 0, "配置模板不符合公开字段或占位值约束")
		}
		if sep, err := r.ReadByte(); err != nil || sep != '\n' {
			return incomplete
		}
	}
	if _, err := r.ReadByte(); err != io.EOF {
		return incomplete
	}
	return nil
}

func main() {
	a := audit{out: os.Stderr}
	var err error
	switch {
	case len(os.Args) == 1:
		err = a.check(".")
	case len(os.Args) == 3 && os.Args[1] == "--history":
		err = a.history(".", os.Args[2])
	default:
		err = incomplete
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "检查未完成，请确认参数、Git 对象和历史完整。用法：check-public [--history HEAD|BASE..HEAD]")
		os.Exit(1)
	}
	if a.commit > 0 {
		fmt.Printf("已检查 %d 个提交。请人工核对公开身份、时间、标签及附件。\n", a.commit)
	} else {
		fmt.Printf("已检查暂存区中的 %d 个条目。仍需人工核对发布内容。\n", a.count)
	}
	if a.found {
		os.Exit(1)
	}
}

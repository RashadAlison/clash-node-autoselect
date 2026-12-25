package main

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
)

var publicIdentity = regexp.MustCompile(`(?i)^(author|committer) ([a-z0-9-]+) <(?:[0-9]+\+)?([a-z0-9-]+)@users\.noreply\.github\.com> [0-9]+ [+-][0-9]{4}$`)

// Inspect raw commit objects, without mailmap rewriting or pretty-print filters.
func (a *audit) metadata(raw []byte) error {
	headers, msg, ok := bytes.Cut(raw, []byte("\n\n"))
	if !ok {
		return incomplete
	}
	author, committer := false, false
	for line := range bytes.SplitSeq(headers, []byte("\n")) {
		switch {
		case bytes.HasPrefix(line, []byte("author ")):
			author = true
		case bytes.HasPrefix(line, []byte("committer ")):
			committer = true
		default:
			if label := finding(line); label != "" {
				a.found = true
				fmt.Fprintf(a.out, "提交 %d 元数据疑似含有%s\n", a.commit, label)
			}
			continue
		}
		match := publicIdentity.FindSubmatch(line)
		if match == nil || !bytes.EqualFold(match[2], match[3]) {
			a.found = true
			fmt.Fprintf(a.out, "提交 %d 请核对作者或提交者身份及隐私邮箱\n", a.commit)
		}
	}
	if !author || !committer {
		return incomplete
	}
	return a.scan(0, bytes.NewReader(msg))
}

func (a *audit) history(dir, rev string) error {
	shallow, err := git(dir, "rev-parse", "--is-shallow-repository").Output()
	if err != nil || string(shallow) != "false\n" || rev == "" || strings.HasPrefix(rev, "-") {
		return incomplete
	}
	ids, err := git(dir, "rev-list", "--reverse", "--end-of-options", rev, "--").Output()
	if err != nil || len(ids) == 0 {
		return incomplete
	}
	for _, id := range strings.Fields(string(ids)) {
		a.commit++
		raw, err := git(dir, "cat-file", "commit", id).Output()
		if err != nil || a.metadata(raw) != nil {
			return incomplete
		}
		// Match ls-files --stage framing so both paths use the same checks.
		tree, err := git(dir, "ls-tree", "--full-tree", "-rz", "--format=%(objectmode) %(objectname) 0%x09%(path)", id).Output()
		if err != nil || a.checkTree(dir, tree) != nil {
			return incomplete
		}
	}
	return nil
}

// Command demo-client exercises the desktop protocol on simulated nodes.
package main

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"clash-node-autoselect/native/control"
)

type reply struct {
	V                 int
	OK                *bool
	Current, Revision string
	Until             *int64
	Events            []struct{ New, Result string }
}

func demo(send *json.Encoder, out *bufio.Reader) error {
	// Only fixed commands and a validated revision go into requests.
	call := func(req control.Request, wantOK bool) (reply, error) {
		if err := send.Encode(req); err != nil {
			return reply{}, err
		}
		var r reply
		line, err := out.ReadSlice('\n')
		if err != nil || !utf8.Valid(line) || json.Unmarshal(line, &r) != nil ||
			r.V != 1 || r.OK == nil || *r.OK != wantOK {
			return reply{}, fmt.Errorf("%s 未收到有效的预期响应", req.Op)
		}
		return r, nil
	}

	var prev reply
	for _, step := range []struct{ op, target, current, event, mode string }{
		{"", "", "JP Demo", "", "自动选择"},
		{"switch", "SG Demo", "SG Demo", "成功", "手选保护"},
		{"switch", "US Demo", "SG Demo", "已回退", "手选保护"},
		{"resume", "", "SG Demo", "", "自动选择"},
	} {
		rollback := step.event == "已回退"
		if step.op != "" {
			req := control.Request{V: 1, Op: step.op, Target: step.target, Revision: prev.Revision}
			if _, err := call(req, !rollback); err != nil {
				return err
			}
		}
		// Always refresh the selection, even after the failed switch.
		r, err := call(control.Request{V: 1, Op: "status"}, true)
		if err != nil {
			return err
		}
		if _, err := hex.DecodeString(r.Revision); err != nil || len(r.Revision) != 64 ||
			(r.Revision == prev.Revision) != rollback {
			return errors.New("状态 revision 异常")
		}
		if r.Current != step.current || r.Until == nil || (rollback && *r.Until != *prev.Until) ||
			(step.op == "switch" && *r.Until <= time.Now().Unix()) || (step.op != "switch" && *r.Until != 0) {
			return errors.New("当前节点或手选保护异常")
		}
		if step.event != "" && (len(r.Events) == 0 || r.Events[0].New != step.target || r.Events[0].Result != step.event) {
			return errors.New("切换事件异常")
		}
		fmt.Printf("当前节点 %s  %s  %s %s\n", r.Current, step.mode, step.target, step.event)
		prev = r
	}
	return nil
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func main() {
	if len(os.Args) != 2 {
		log.Fatal("用法 go run ./native/examples/demo-client <node-agent 文件路径>")
	}
	path, err := filepath.Abs(os.Args[1])
	if err != nil || strings.HasPrefix(filepath.ToSlash(path), "//") {
		log.Fatal("请指定本地 node-agent 文件")
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		log.Fatal("找不到指定的 node-agent 文件")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--demo")
	in, err := cmd.StdinPipe()
	check(err)
	out, err := cmd.StdoutPipe()
	check(err)
	check(cmd.Start())
	err = demo(json.NewEncoder(in), bufio.NewReaderSize(out, control.MaxReply))
	in.Close()
	out.Close()
	check(errors.Join(err, cmd.Wait(), ctx.Err()))
}

package main

import (
	"clash-node-autoselect/native/backend"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"syscall"
)

func main() {
	args := os.Args[1:]
	if slices.Equal(args, []string{"--version"}) {
		fmt.Println(backend.Version)
		return
	}
	if len(args) == 0 || (args[0] != "--demo" && args[0] != "--stdio") {
		platformMain()
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := serve(ctx, args)
	cancel()
	if err != nil && !errors.Is(err, context.Canceled) {
		// Errors from the OS and controller may include private paths or data.
		fmt.Fprintln(os.Stderr, "后台启动或通信失败，请核对参数、文件权限、配置和控制器状态")
		os.Exit(1)
	}
}

// The parent owns both pipes. stdout carries protocol responses only.
func serve(ctx context.Context, args []string) error {
	// Inherited stdin may not support deadlines or interruption by Close.
	// Keep that blocking descriptor outside the service shutdown path.
	input, writer := io.Pipe()
	defer input.Close()
	go func() {
		_, err := io.Copy(writer, os.Stdin)
		writer.CloseWithError(err)
	}()
	switch {
	case slices.Equal(args, []string{"--demo"}):
		return backend.RunDemo(ctx, input, os.Stdout)
	case slices.Equal(args, []string{"--stdio"}), slices.Equal(args, []string{"--stdio", "--manage"}):
		return backend.RunDesktop(ctx, len(args) == 2, input, os.Stdout)
	default:
		return errors.New("参数无效")
	}
}

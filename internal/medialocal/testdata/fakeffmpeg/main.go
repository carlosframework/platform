// Command fakeffmpeg is ffmpeg and ffprobe for TestLocalEndToEndMinio:
// the handler's ok-video scenario (internal/mediahandler/run_test.go) as
// a program the codec can run, since a built carlos-media cannot reach
// a test binary's helper (plan 3 preflight F29). The codec gives its
// children a fixed environment, so the fixtures sit beside this binary:
// ok-av.json (ffprobe's answer) and video.mp4 (Task 4's encode).
//
//   - -version: an ffmpeg version line;
//   - -of: ffprobe's answer for the source;
//   - otherwise an encode: its last argument, which must not exist,
//     gets video.mp4's bytes or a minimal JPEG for poster.jpg.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const versionLine = "ffmpeg version 7.1.5-0+deb13u1 Copyright (c) 2000-2025 the FFmpeg developers\nbuilt with gcc 14\n"

// jpeg is a JPEG's start and end markers around a few bytes.
var jpeg = []byte{0xff, 0xd8, 0xff, 0xe0, 0, 0x10, 'J', 'F', 'I', 'F', 0, 0xff, 0xd9}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeffmpeg:", err)
		return 1
	}
	dir := filepath.Dir(exe)
	switch {
	case slices.Contains(args, "-version"):
		fmt.Print(versionLine)
		return 0
	case slices.Contains(args, "-of"):
		for i, a := range args {
			if a == "-show_entries" && i+1 < len(args) && strings.HasPrefix(args[i+1], "packet=") {
				fmt.Fprintln(os.Stderr, "fakeffmpeg: no packet pass for ok-video")
				return 1
			}
		}
		return copyOut(filepath.Join(dir, "ok-av.json"))
	case len(args) == 0:
		fmt.Fprintln(os.Stderr, "fakeffmpeg: no arguments")
		return 1
	}
	out := args[len(args)-1]
	var data []byte
	switch filepath.Base(out) {
	case "video.mp4":
		if data, err = os.ReadFile(filepath.Join(dir, "video.mp4")); err != nil {
			fmt.Fprintln(os.Stderr, "fakeffmpeg:", err)
			return 1
		}
	case "poster.jpg":
		data = jpeg
	default:
		fmt.Fprintln(os.Stderr, "fakeffmpeg: an unexpected output")
		return 1
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		_, err = f.Write(data)
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeffmpeg:", err)
		return 1
	}
	return 0
}

// copyOut writes the file at path to stdout.
func copyOut(path string) int {
	b, err := os.ReadFile(path)
	if err == nil {
		_, err = os.Stdout.Write(b)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeffmpeg:", err)
		return 1
	}
	return 0
}

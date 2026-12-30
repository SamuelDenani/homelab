// Command app is what the end-to-end tests deploy.
package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func main() {
	switch os.Args[1] {
	case "serve": // leaves in the volume the version that first ran
		if _, err := os.Stat("/data/first"); err != nil {
			b, _ := os.ReadFile("/version")
			_ = os.WriteFile("/data/first", b, 0o644)
		}
		time.Sleep(time.Hour)
	case "crash":
		time.Sleep(100 * time.Millisecond)
		os.Exit(3)
	case "done":
	case "healthy": // unless the version says otherwise
		if b, _ := os.ReadFile("/version"); strings.Contains(string(b), "broken") {
			os.Exit(1)
		}
	case "seed": // files that a careless copy would bring back wrong
		must(os.Remove("/data/from-image"))
		must(os.WriteFile("/data/private", []byte("p"), 0o600))
		must(os.MkdirAll("/data/folder/empty", 0o711))
		must(os.Symlink("../private", "/data/folder/link"))
		must(os.Link("/data/private", "/data/hard"))
		must(os.Chtimes("/data/private", time.Unix(1e9, 0), time.Unix(1e9, 0)))
		must(os.Chmod("/data", os.ModeSetgid|0o750))
	case "write":
		must(os.WriteFile(os.Args[2], []byte(os.Args[3]), 0o600))
	case "tree":
		must(filepath.WalkDir("/data", func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			s := info.Sys().(*syscall.Stat_t)
			target, _ := os.Readlink(path)
			fmt.Println(path, info.Mode(), s.Uid, s.Gid, s.Nlink, info.ModTime().Unix(), target)
			return nil
		}))
	case "env":
		fmt.Print(os.Getenv(os.Args[2]))
	case "cat":
		b, err := os.ReadFile(os.Args[2])
		if err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		fmt.Print(string(b))
	}
}

func must(err error) {
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
}

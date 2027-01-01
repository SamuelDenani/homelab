// Command app is what the end-to-end tests deploy.
package main

import (
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func main() {
	if os.Args[1] == "serve" || os.Args[1] == "web" {
		_ = os.Remove("/data/sick")
	}
	switch os.Args[1] {
	case "serve": // leaves in the volume the version that first ran
		if _, err := os.Stat("/data/first"); err != nil {
			b, _ := os.ReadFile("/version")
			_ = os.WriteFile("/data/first", b, 0o644)
		}
		time.Sleep(time.Hour)
	case "web": // on a port, or on a socket: tells a browser the version and who is asking, and echoes what an upgrade sends
		network := "tcp"
		if strings.HasPrefix(os.Args[2], "/") {
			network = "unix"
			_ = os.Remove(os.Args[2])
		}
		l, err := net.Listen(network, os.Args[2])
		must(err)
		must(http.Serve(l, http.HandlerFunc(web)))
	case "crash":
		time.Sleep(100 * time.Millisecond)
		os.Exit(3)
	case "done":
	case "healthy": // unless the version says otherwise
		if b, _ := os.ReadFile("/version"); strings.Contains(string(b), "broken") {
			os.Exit(1)
		}
		if _, err := os.Stat("/data/sick"); err == nil { // until it starts again
			os.Exit(1)
		}
	case "reach":
		conn, err := net.Dial("tcp", os.Args[2])
		must(err)
		conn.Close()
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

func web(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Upgrade") == "" {
		if r.Header.Get("Sec-Fetch-Site") != "none" { // some apps show a page to nobody else
			http.Error(w, "only for a browser", http.StatusForbidden)
			return
		}
		version, _ := os.ReadFile("/version")
		fmt.Fprintf(w, "%s host=%s login=%s other=%s", version, r.Host, r.Header.Get("Tailscale-User-Login"), r.Header.Get("Tailscale-User-Name"))
		return
	}
	conn, buffered, err := http.NewResponseController(w).Hijack()
	must(err)
	defer conn.Close()
	_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	_, _ = io.Copy(conn, buffered)
}

func must(err error) {
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
}

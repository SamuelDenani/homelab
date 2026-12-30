// Command app is what the end-to-end tests deploy.
package main

import (
	"fmt"
	"os"
	"strings"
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

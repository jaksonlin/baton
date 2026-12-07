//go:build !windows

package note

import (
	"bytes"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
)

// WriteClipboard copies UTF-8 text to the system clipboard on macOS (pbcopy) or Linux (wl-copy/xclip/xsel).
func WriteClipboard(text string) error {
	var candidates [][]string
	if runtime.GOOS == "darwin" {
		candidates = [][]string{{"pbcopy"}}
	} else {
		candidates = [][]string{
			{"wl-copy"},
			{"xclip", "-selection", "clipboard"},
			{"xsel", "--clipboard", "--input"},
		}
	}

	var tried []string
	for _, argv := range candidates {
		path, err := exec.LookPath(argv[0])
		if err != nil {
			continue
		}
		tried = append(tried, argv[0])
		cmd := exec.Command(path, argv[1:]...)
		cmd.Stdin = strings.NewReader(text)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s failed: %w (%s)", argv[0], err, strings.TrimSpace(stderr.String()))
		}
		return nil
	}
	if len(tried) == 0 {
		return fmt.Errorf("no clipboard utility found for %s (tried pbcopy/wl-copy/xclip/xsel)", runtime.GOOS)
	}
	return fmt.Errorf("clipboard write failed")
}

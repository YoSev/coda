package fn

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/yosev/coda/internal/utils"
)

// openTimeout bounds how long the system opener may take to hand the file
// over to its application. The opener does not wait for the application.
const openTimeout = 30 * time.Second

// openCommand returns the command that opens path with its default
// application on the given operating system. A variable so tests can replace it.
var openCommand = func(goos, path string) (string, []string) {
	switch goos {
	case "darwin":
		return "open", []string{path}
	case "windows":
		// unlike "cmd /c start", rundll32 passes the path through untouched,
		// so paths containing &, ^ or quotes work
		return "rundll32", []string{"url.dll,FileProtocolHandler", path}
	default:
		return "xdg-open", []string{path}
	}
}

func (f *fnFile) open(ctx context.Context, j json.RawMessage) (json.RawMessage, error) {
	return utils.HandleJSON(j, func(params *sourceFileParams) (json.RawMessage, error) {
		if params.Source == "" {
			return nil, fmt.Errorf("missing source")
		}
		path, err := filepath.Abs(params.Source)
		if err != nil {
			return nil, err
		}
		if _, err := os.Stat(path); err != nil {
			return nil, err
		}

		ctx, cancel := context.WithTimeout(ctx, openTimeout)
		defer cancel()

		name, args := openCommand(runtime.GOOS, path)
		cmd := exec.CommandContext(ctx, name, args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr

		if err := cmd.Run(); err != nil {
			if msg := strings.TrimSpace(stderr.String()); msg != "" {
				return nil, fmt.Errorf("failed to open %s with %s: %v: %s", path, name, err, msg)
			}
			return nil, fmt.Errorf("failed to open %s with %s: %v", path, name, err)
		}

		return utils.ReturnRaw(path), nil
	})
}

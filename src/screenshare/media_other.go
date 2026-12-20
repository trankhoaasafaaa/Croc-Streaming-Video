//go:build !windows

package screenshare

import (
	"errors"
	"os/exec"
)

func prepareMediaProcess(*exec.Cmd) {}

func captureInput(quality) ([]string, error) {
	return nil, errors.New("screen capture requires native Windows 10/11 with FFmpeg gdigrab")
}

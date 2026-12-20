//go:build windows

package screenshare

import (
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"syscall"

	"golang.org/x/sys/windows"
)

func prepareMediaProcess(cmd *exec.Cmd) {
	// The Go CLI owns Ctrl+C and shuts down the child through its context.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
}

func captureInput(q quality) ([]string, error) {
	user32 := windows.NewLazySystemDLL("user32.dll")
	metrics := user32.NewProc("GetSystemMetrics")
	// DPI awareness keeps these dimensions in the same pixels gdigrab captures.
	aware := user32.NewProc("SetProcessDPIAware")
	if err := aware.Find(); err == nil {
		aware.Call()
	}
	width, _, _ := metrics.Call(0)  // SM_CXSCREEN
	height, _, _ := metrics.Call(1) // SM_CYSCREEN
	if width == 0 || height == 0 {
		return nil, errors.New("cannot query the primary desktop; launch from an interactive Windows session")
	}
	return []string{"-f", "gdigrab", "-framerate", strconv.Itoa(profiles[q.index].fps),
		"-draw_mouse", "1", "-offset_x", "0", "-offset_y", "0",
		"-video_size", fmt.Sprintf("%dx%d", width, height), "-i", "desktop"}, nil
}

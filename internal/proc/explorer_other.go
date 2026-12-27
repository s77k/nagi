//go:build !windows

package proc

import "errors"

// OpenExplorer is Windows-only: the rest of the app hardcodes explorer.exe for
// "reveal in folder", and there is nothing to raise on other platforms.
func OpenExplorer(target string) error {
	return errors.New("仅 Windows 支持打开资源管理器")
}

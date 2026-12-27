//go:build !windows

package proc

// decodeNative has nothing to convert on other platforms: POSIX locales reach
// us as UTF-8 already, so DecodeText leaves the bytes alone.
func decodeNative(string) (string, bool) { return "", false }

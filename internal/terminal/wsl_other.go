//go:build !windows

package terminal

func detectWSLDistrosWindows() []WSLDistro {
	return nil
}

//go:build !darwin || ios

package host

func runMainThread(fn func()) { fn() }

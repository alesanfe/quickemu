//go:build windows

package qelib

// netfd_windows.go — honest refusal: SCM_RIGHTS fd-passing over a
// unix control socket has no Windows analogue (the managed-net
// agent itself cannot run there). Callers get a clear error, not a
// half-implemented transport.
func NetTapFd(name string) (int, error) {
	return -1, errNoUnix("managed-network tap fd (" + name + ")")
}

func NetTapFdVlan(name string, vid int) (int, error) {
	return -1, errNoUnix("managed-network tap fd (" + name + ")")
}

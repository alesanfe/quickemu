package main

// isoTestPayload returns download-fixture bytes that pass fetch's
// checksum-less .iso ISO9660 sniff (fetch.go): the file must be large
// enough to reach the volume-descriptor area and carry a CD001
// descriptor at sector 16. seed keeps a recognisable prefix so tests
// asserting on payload content still see it.
func isoTestPayload(seed string) []byte {
	buf := make([]byte, 4<<20)
	copy(buf, seed)
	copy(buf[16*2048:], "\x01CD001\x01")
	return buf
}

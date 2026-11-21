// scrape_harness_tail_test.go — bodyFor tail band (split of scrape_harness_test.go)
package main

// bodyForTail: second half of the URL-keyed fixture switch — bodyFor
// delegates here when its first band does not match.
func bodyForTail(url string) (string, error) {
	if b, ok := matchBody(url, bodyRulesTail); ok {
		return b, nil
	}
	// generic index page: iso links + version dirs + current.iso
	return `<a href="backbox-8-desktop-amd64.iso">b</a>
		<a href="batocera-x86_64-40.img.gz">bt</a>
		<a href="EndeavourOS-mercury.iso">e</a>
		<a href="9front-10000.amd64.iso">9</a>
		<a href="9front-9000.amd64.iso">9</a>
		<a href="pentoo-full-2024x.iso">p</a>
		<a href="tsurugi_linux_2.0.iso">t</a>
		<a href="vitalinux-3.5-2024-desktop-amd64.iso">v</a>
		<a href="TUXEDO-OS-2-20240101-current.iso">tx</a>
		<a href="Zorin-OS-17.1-Core-64-bit.iso">z</a>
		<a href="MAX-13.0.iso">mx</a>
		<a href="cachyos-x86_64.iso">c</a>
		&ISO/desktop;x;https://m/cachyos-desktop.iso;y
		`, nil
}

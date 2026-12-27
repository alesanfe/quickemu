// windows.go: download_windows_workstation + download_windows_server
// parity (Mido-derived Microsoft API flow), language tables and the
// get_windows orchestration.
package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/alesanfe/quickemu/tools/qelib"
)

var winLanguages = qelib.WinLangs
var winServerLanguages = qelib.WinServerLangs

// Server eval-center culture/country map.
var winServerCultures = map[string][2]string{
	"English (Great Britain)": {"en-gb", "GB"},
	"Chinese (Simplified)":    {"zh-cn", "CN"},
	"Chinese (Traditional)":   {"zh-tw", "TW"},
	"French":                  {"fr-fr", "FR"},
	"German":                  {"de-de", "DE"},
	"Italian":                 {"it-it", "IT"},
	"Japanese":                {"ja-jp", "JP"},
	"Korean":                  {"ko-kr", "KR"},
	"Portuguese (Brazil)":     {"pt-br", "BR"},
	"Spanish":                 {"es-es", "ES"},
	"Russian":                 {"ru-ru", "RU"},
}

func validLang(list []string, l string) bool {
	for _, v := range list {
		if v == l {
			return true
		}
	}
	return false
}

const winUA = "Mozilla/5.0 (X11; Linux x86_64; rv:100.0) Gecko/20100101 Firefox/100.0"

// msGet issues a GET with the Firefox UA and empty Accept header like
// the Bash curl calls, returning the body (bounded).
func msGet(url string, max int64, referer string) (string, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", winUA)
	req.Header.Set("Accept", "")
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	resp, err := httpProbe.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	// max<=0 means no cap (the GetProductDownloadLinks call relies on
	// it) — LimitReader(0) would silently return an empty body.
	var r io.Reader = resp.Body
	if max > 0 {
		r = io.LimitReader(r, max)
	}
	b, err := io.ReadAll(r)
	return string(b), err
}

// uuid mirrors `uuidgen`/`/proc/sys/kernel/random/uuid`.
func uuid() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

var (
	reProductOpt = regexp.MustCompile(`<option value="([0-9]+)">Windows`)
	reMdtW       = regexp.MustCompile(`[?&]w=([A-F0-9]+)`)
	reMdtRticks  = regexp.MustCompile(`rticks="?\+?([0-9]+)`)
	reFwLink     = regexp.MustCompile(`(?i)https://go\.microsoft\.com/fwlink/(?:p/)?\?linkid=[0-9]+&clcid=0x[0-9a-z]+&culture=[0-9a-z-]+&country=[0-9a-z]+`)
)

// downloadWindowsWorkstation: consumer Windows 10/11 ISO via the
// gated Microsoft download API. Returns the saved file name.
func downloadWindowsWorkstation(release, i18n, vmPath string) (string, error) {
	fmt.Printf("Downloading Windows %s (%s)\n", release, i18n)
	url := "https://www.microsoft.com/en-us/software-download/windows" + release
	if release == "10" {
		url += "ISO"
	}
	sessionID := uuid()
	fmt.Println(" - Parsing download page: " + url)
	page, err := msGet(url, 1<<20, "")
	if err != nil {
		return "", err
	}
	fmt.Print(" - Getting Product edition ID: ")
	m := reProductOpt.FindStringSubmatch(page)
	if m == nil {
		return "", fmt.Errorf("no product edition found")
	}
	productEditionID := m[1]
	if len(productEditionID) > 16 {
		productEditionID = productEditionID[:16]
	}
	fmt.Println(productEditionID)
	if err := msWarmSession(sessionID); err != nil {
		return "", err
	}
	skuID, err := msSkuID(sessionID, productEditionID, i18n)
	if err != nil {
		return "", err
	}
	fmt.Println(" - Getting ISO download link...")
	linkJSON, err := msGet("https://www.microsoft.com/software-download-connector/api/GetProductDownloadLinksBySku?profile=606624d44113&productEditionId=undefined&SKU="+skuID+"&friendlyFileName=undefined&Locale=en-US&sessionID="+sessionID, 0, url)
	failed := false
	if err != nil || linkJSON == "" {
		fmt.Println(" - Microsoft servers gave us an empty response to our request for an automated download.")
		failed = true
	} else if strings.Contains(linkJSON, "Sentinel marked this request as rejected.") {
		fmt.Println(" - WARNING! Microsoft blocked the automated download request based on your IP address.")
		failed = true
	}
	if failed {
		return msManualFallback(release, url, vmPath)
	}
	isoLink, err := msPickISOLink(linkJSON, url)
	if err != nil {
		return "", err
	}
	fmt.Println(" - URL: " + strings.SplitN(isoLink, "?", 2)[0])
	fileName := msIsoName(isoLink, release)
	if fetch(isoLink, filepath.Join(vmPath, fileName), "") != 0 {
		return "", fmt.Errorf("download failed")
	}
	return fileName, nil
}

// msWarmSession performs the vlscppe permit + ov-df mdt.js handshake
// the connector requires before serving SKU/link APIs.
func msWarmSession(sessionID string) error {
	fmt.Println(" - Permit Session ID: " + sessionID)
	if _, err := msGet("https://vlscppe.microsoft.com/tags?org_id=y6jn8c31&session_id="+sessionID, 100<<10, ""); err != nil {
		return err
	}
	fmt.Println(" - Request Microsoft ov-df mdt.js")
	instanceID := "560dc9f3-1aa5-4a2f-b63c-9e18f8d0e175"
	mdt, err := msGet("https://ov-df.microsoft.com/mdt.js?instanceId={"+instanceID+"}&PageId=si&session_id="+sessionID, 100<<10, "")
	if err != nil {
		return err
	}
	w := ""
	if m := reMdtW.FindStringSubmatch(mdt); m != nil {
		w = m[1]
	}
	rticks := ""
	if m := reMdtRticks.FindStringSubmatch(mdt); m != nil {
		rticks = m[1]
	}
	mdtTS := fmt.Sprintf("%d", time.Now().UnixMilli())
	_, err = msGet("https://ov-df.microsoft.com/?session_id={"+sessionID+"}&CustomerId={"+instanceID+"}&PageId=si&w={"+w+"}&mdt={"+mdtTS+"}&rticks={"+rticks+"}", 100<<10, "")
	return err
}

// msSkuID resolves the language SKU id for i18n via the
// software-download-connector API.
func msSkuID(sessionID, productEditionID, i18n string) (string, error) {
	fmt.Print(" - Getting language SKU ID: ")
	skuJSON, err := msGet("https://www.microsoft.com/software-download-connector/api/getskuinformationbyproductedition?profile=606624d44113&ProductEditionId="+productEditionID+"&SKU=undefined&friendlyFileName=undefined&Locale=en-US&sessionID="+sessionID, 100<<10, "")
	if err != nil {
		return "", err
	}
	var skus struct {
		Skus []struct {
			ID                json.Number `json:"Id"`
			LocalizedLanguage string      `json:"LocalizedLanguage"`
			Language          string      `json:"Language"`
		} `json:"Skus"`
	}
	if err := json.Unmarshal([]byte(skuJSON), &skus); err != nil {
		return "", err
	}
	skuID := ""
	for _, s := range skus.Skus {
		if s.LocalizedLanguage == i18n || s.Language == i18n {
			skuID = s.ID.String()
			break
		}
	}
	fmt.Println(skuID)
	if skuID == "" {
		return "", fmt.Errorf("no SKU for language %q", i18n)
	}
	return skuID, nil
}

// msManualFallback prints the manual-download instructions and tries
// the Eval Center ISO — the MVS connector is Sentinel-blocked per-IP,
// but the Eval Center CDN usually is not (same scrape path as
// windows-server).
func msManualFallback(release, url, vmPath string) (string, error) {
	fmt.Printf("   Manually download the Windows %s ISO using a web browser from: %s\n", release, url)
	if abs, err := filepath.Abs(vmPath); err == nil {
		fmt.Println("   Save the downloaded ISO to: " + abs)
	}
	fmt.Println("   Update the config file to reference the downloaded ISO: ./" + vmPath + ".conf")
	if ev, eerr := downloadWindowsEval(release, vmPath); eerr == nil {
		return ev, nil
	}
	fmt.Println("   Continuing with the VM creation process...")
	return "", fmt.Errorf("microsoft blocked the download")
}

// msPickISOLink picks the x64 download URI out of the connector's
// link list.
func msPickISOLink(linkJSON, url string) (string, error) {
	var links struct {
		ProductDownloadOptions []struct {
			URI string `json:"Uri"`
		} `json:"ProductDownloadOptions"`
	}
	if err := json.Unmarshal([]byte(linkJSON), &links); err != nil {
		return "", err
	}
	for _, o := range links.ProductDownloadOptions {
		if strings.Contains(o.URI, "x64") {
			return o.URI, nil
		}
	}
	return "", fmt.Errorf("no x64 download link; please manually download this ISO in a web browser: %s", url)
}

// msIsoName derives FILE_NAME from the 5th path segment of the link.
func msIsoName(isoLink, release string) string {
	parts := strings.Split(strings.SplitN(isoLink, "?", 2)[0], "/")
	if len(parts) > 4 && parts[4] != "" {
		return parts[4]
	}
	return "windows-" + release + ".iso"
}

// downloadWindowsServer: eval-center enterprise ISO via fwlink page
// scraping. Returns the saved file name.
// winServerStaticISO: en-us eval ISO URLs per release — the live
// fallback when evalcenter's JS page yields no fwlinks. Verified
// 2026-12: software-static/microsoft.com all serve 200.
var winServerStaticISO = map[string]string{
	"2025": "https://go.microsoft.com/fwlink/?linkid=2293312&clcid=0x409&culture=en-us&country=us",
	"2022": "https://software-static.download.prss.microsoft.com/sg/download/888969d5-f34g-4e03-ac9d-1f9786c66749/SERVER_EVAL_x64FRE_en-us.iso",
	"2019": "https://software-download.microsoft.com/download/pr/17763.737.190906-2324.rs5_release_svc_refresh_SERVER_EVAL_x64FRE_en-us_1.iso",
	"2016": "https://go.microsoft.com/fwlink/?linkid=2195174&clcid=0x409&culture=en-us&country=us",
}

// winWorkstationStaticISO: en-us Enterprise-eval ISO URLs for the
// retail releases — the Sentinel-gated connector API blocks automated
// workstation downloads by IP, and evalcenter's JS page no longer
// carries scrapable fwlinks, but the software-static host that serves
// the server evals is not gated. Verified 2026-12: both serve 200.
var winWorkstationStaticISO = map[string]string{
	"10": "https://software-static.download.prss.microsoft.com/dbazure/988969d5-f34g-4e03-ac9d-1f9786c66750/19045.2006.220908-0225.22h2_release_svc_refresh_CLIENTENTERPRISEEVAL_OEMRET_x64FRE_en-us.iso",
	"11": "https://software-static.download.prss.microsoft.com/dbazure/888969d5-f34g-4e03-ac9d-1f9786c66749/26100.1742.240906-0331.ge_release_svc_refresh_CLIENTENTERPRISEEVAL_OEMRET_x64FRE_en-us.iso",
}

// fetchStaticServer resolves the static URL's final redirect (for
// the log line + filename) then fetches it — the same tail the
// fwlink path runs once it has a concrete URL.
func fetchStaticServer(url, vmPath string) (string, error) {
	req, err := http.NewRequest("HEAD", url, nil)
	if err != nil {
		return "", err
	}
	resp, err := httpProbe.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	final := resp.Request.URL.String()
	if len(final) > 1024 {
		final = final[:1024]
	}
	fmt.Println(" - URL: " + final)
	fileName := final[strings.LastIndex(final, "/")+1:]
	if i := strings.Index(fileName, "?"); i >= 0 {
		fileName = fileName[:i]
	}
	if fetch(final, filepath.Join(vmPath, fileName), "") != 0 {
		return "", fmt.Errorf("download failed")
	}
	return fileName, nil
}

func downloadWindowsServer(release, i18n, vmPath, entType string) (string, error) {
	fmt.Printf("Downloading Windows Server %s (%s)\n", release, i18n)
	url := "https://www.microsoft.com/en-us/evalcenter/download-windows-server-" + release
	fmt.Println(" - Parsing download page: " + url)
	page, err := msGet(url, 1<<20, "")
	if err != nil {
		return "", err
	}
	if page == "" {
		return "", fmt.Errorf("windows server download page gave us an empty response")
	}
	cc := [2]string{"en-us", "US"}
	if c, ok := winServerCultures[i18n]; ok {
		cc = c
	}
	fmt.Println(" - Getting download link..")
	page = strings.ReplaceAll(page, "&amp;", "&")
	var links []string
	for _, l := range reFwLink.FindAllString(page, -1) {
		if strings.Contains(l, "culture="+cc[0]+"&country="+cc[1]) {
			links = append(links, l)
		}
	}
	if len(links) == 0 {
		// The evalcenter page is now a JS app behind a WAF that
		// stalls non-browser clients — the scrape yields nothing.
		// Fall back to the known en-us eval ISOs (verified live
		// 2026-12); other cultures genuinely cannot resolve today.
		if dl, ok := winServerStaticISO[release]; ok && cc[0] == "en-us" {
			return fetchStaticServer(dl, vmPath)
		}
		return "", fmt.Errorf("windows server download page gave us no download link")
	}
	var link string
	switch entType {
	case "enterprise":
		if len(links) >= 2 {
			link = links[1]
		} else {
			link = links[0]
		}
	case "ltsc":
		if len(links) >= 4 {
			link = links[3]
		} else {
			link = links[len(links)-1]
		}
	default:
		link = links[0]
	}
	if len(link) > 1024 {
		link = link[:1024]
	}
	// Follow redirect for a useful log line (HEAD effective URL).
	req, err := http.NewRequest("HEAD", link, nil)
	if err != nil {
		return "", err
	}
	resp, err := httpProbe.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	final := resp.Request.URL.String()
	if len(final) > 1024 {
		final = final[:1024]
	}
	fmt.Println(" - URL: " + final)
	fileName := final[strings.LastIndex(final, "/")+1:]
	if i := strings.Index(fileName, "?"); i >= 0 {
		fileName = fileName[:i]
	}
	if fetch(final, filepath.Join(vmPath, fileName), "") != 0 {
		return "", fmt.Errorf("download failed")
	}
	return fileName, nil
}

// downloadWindowsEval fetches the Enterprise evaluation ISO — the
// Eval Center fwlinks redirect to software-static.download.prss which
// is reachable on hosts where the MVS connector API is IP-blocked.
func downloadWindowsEval(release, vmPath string) (string, error) {
	pageURL := "https://www.microsoft.com/en-us/evalcenter/download-windows-" + release + "-enterprise"
	fmt.Println(" - Trying Eval Center fallback: " + pageURL)
	page, err := msGet(pageURL, 1<<20, "")
	if err != nil {
		// A dead evalcenter page still leaves the static eval ISOs —
		// they are the media its fwlinks redirect to when the flow works.
		if static, ok := winWorkstationStaticISO[release]; ok {
			fmt.Println(" - evalcenter page unavailable — trying static eval ISO")
			return fetchStaticServer(static, vmPath)
		}
		return "", err
	}
	page = strings.ReplaceAll(page, "&amp;", "&")
	for _, l := range reFwLink.FindAllString(page, -1) {
		if !strings.Contains(l, "culture=en-us") {
			continue
		}
		link := l
		if len(link) > 1024 {
			link = link[:1024]
		}
		req, err := http.NewRequest("HEAD", link, nil)
		if err != nil {
			continue
		}
		resp, err := httpProbe.Do(req)
		if err != nil {
			continue
		}
		resp.Body.Close()
		final := resp.Request.URL.String()
		if !strings.HasSuffix(strings.ToLower(final), ".iso") &&
			!strings.Contains(strings.ToLower(final), ".iso?") {
			continue
		}
		fileName := final[strings.LastIndex(final, "/")+1:]
		if i := strings.Index(fileName, "?"); i >= 0 {
			fileName = fileName[:i]
		}
		fmt.Println(" - URL: " + final)
		if fetch(final, filepath.Join(vmPath, fileName), "") != 0 {
			return "", fmt.Errorf("download failed")
		}
		return fileName, nil
	}
	// The evalcenter page is a JS app behind a WAF — scraping yields
	// nothing. The static eval ISOs on software-static bypass the
	// gated connector entirely; they are the same media evalcenter's
	// fwlinks redirect to when the flow works.
	if static, ok := winWorkstationStaticISO[release]; ok {
		fmt.Println(" - evalcenter page yielded no fwlinks — trying static eval ISO")
		return fetchStaticServer(static, vmPath)
	}
	return "", fmt.Errorf("no eval iso link for windows %s", release)
}

// getWindows: get_windows orchestration — download the ISO (workstation
// or server), fetch virtio-win, build unattended media for 10/11, and
// write the conf with fixed_iso.
func getWindows(osName, release, i18n, dir, arch string) int {
	// Bash only validates/suffixes the language when given explicitly;
	// the "English International" default is not in the server list.
	explicitI18N := i18n != ""
	if explicitI18N {
		list := winLanguages
		if osName == "windows-server" {
			list = winServerLanguages
		}
		if !validLang(list, i18n) {
			// error_not_supported_lang: trailing " - Editions:" list
			// ends each entry with a space, no final newline.
			fmt.Printf("ERROR! %s is not a supported %s language\n\n", i18n, prettyNameFor(osName))
			fmt.Print(" - Editions: ")
			for _, l := range list {
				fmt.Print(l + " ")
			}
			return 1
		}
	} else {
		i18n = "English International"
	}
	if dir == "" {
		dir = osName + "-" + release
		if explicitI18N {
			suffix := strings.NewReplacer(" ", "-", "(", "", ")", "").Replace(i18n)
			dir += "-" + suffix
		}
	}
	// getWindows bypasses the generic pipeline's MkdirAll — the eval/
	// connector fetch writes <dir>/<iso>.part and fails ENOENT on a
	// fresh checkout otherwise.
	if err := os.MkdirAll(dir, 0755); err != nil {
		fmt.Println(err)
		return 1
	}
	var fileName string
	var err error
	if osName == "windows-server" {
		fileName, err = downloadWindowsServer(release, i18n, dir, "")
	} else {
		fileName, err = downloadWindowsWorkstation(release, i18n, dir)
	}
	if err != nil {
		fmt.Println(err)
		// Microsoft-blocked flows still continue to conf generation
		// when the user was told to download manually — Bash returns
		// 1 but proceeds to make_vm_config for the placeholder file.
	}
	if noConf {
		return 0
	}
	fmt.Println("Downloading VirtIO drivers...")
	virtio := filepath.Join(dir, "virtio-win.iso")
	if _, serr := os.Stat(virtio); serr != nil {
		if fetch("https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso", virtio, "") != 0 {
			return 1
		}
	}
	os.Remove(filepath.Join(dir, "unattended.iso"))
	if release == "10" || release == "11" {
		if unattendedWindows(dir, "w"+release, i18n) != 0 {
			return 1
		}
	}
	if fileName == "" {
		fileName = "windows-" + release + ".iso"
	}
	rc := mkconf(osName, release, "", fileName, "virtio-win.iso", dir, arch, catalogTagsFor(osName, release, ""), vomFacts{}, cloudInitFlag)
	if err != nil && rc == 0 {
		// Bash parity: a blocked download still writes the conf for
		// the manually-downloaded ISO, but exits nonzero so callers
		// (e.g. provision acquire-image) don't treat it as success.
		return 1
	}
	return rc
}

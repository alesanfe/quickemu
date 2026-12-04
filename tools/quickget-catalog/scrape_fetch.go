// scrape_fetch.go — shared fetch/resolve helpers for the scrape
// resolvers: GitHub releases API, SourceForge, directory indexes and
// checksum-manifest lookups. Also hosts errScrapeSkip, the sentinel
// sub-resolvers return for OS names outside their mechanism group.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// ghRelease mirrors the fields resolvers need from a GitHub release:
// lifecycle flags gate stable-vs-prerelease selection, assets carry
// the download URLs.
type ghRelease struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

// ghReleases fetches a repo's releases newest-first. Drafts are
// dropped outright; prereleases are kept but rank BELOW stable —
// repos that only publish prereleases still resolve through the
// stable-first, prerelease-fallback passes (the haos 18.5.rc1 case:
// a trimmed stable release must not lose to an asset-rich RC).
func ghReleases(repo string) ([]ghRelease, error) {
	body, err := fetchString("https://api.github.com/repos/" + repo + "/releases?per_page=10")
	if err != nil {
		return nil, err
	}
	var rels []ghRelease
	if err := json.Unmarshal([]byte(body), &rels); err != nil {
		return nil, fmt.Errorf("%s: releases parse: %w", repo, err)
	}
	var out []ghRelease
	for _, r := range rels {
		if !r.Draft {
			out = append(out, r)
		}
	}
	return out, nil
}

// ghEachAsset calls fn per asset URL, stable releases first, then
// prereleases — until fn reports a hit.
func ghEachAsset(rels []ghRelease, fn func(url string) bool) {
	for _, wantPre := range []bool{false, true} {
		for _, r := range rels {
			if r.Prerelease != wantPre {
				continue
			}
			for _, a := range r.Assets {
				if fn(a.BrowserDownloadURL) {
					return
				}
			}
		}
	}
}

// ghISO returns the first asset URL matching re, preferring stable
// releases over prereleases.
func ghISO(repo, re string) (string, string, error) {
	rels, err := ghReleases(repo)
	if err != nil {
		return "", "", err
	}
	r := regexp.MustCompile(re)
	var hit string
	ghEachAsset(rels, func(u string) bool {
		if r.MatchString(u) {
			hit = u
			return true
		}
		return false
	})
	if hit == "" {
		return "", "", fmt.Errorf("%s: no asset matching %s", repo, re)
	}
	return hit, "", nil
}

// ghMatchAssets walks releases stable-first then prereleases and
// captures the first asset URL matching isoRe and (independently)
// sumRe. The iso asset and its checksum sibling may live in
// different releases, so both scan the whole sequence.
func ghMatchAssets(repo, isoRe, sumRe string) (string, string, error) {
	rels, err := ghReleases(repo)
	if err != nil {
		return "", "", err
	}
	ir := regexp.MustCompile(isoRe)
	sr := regexp.MustCompile(sumRe)
	var iso, sum string
	ghEachAsset(rels, func(u string) bool {
		if iso == "" && ir.MatchString(u) {
			iso = u
		}
		if sum == "" && sr.MatchString(u) {
			sum = u
		}
		return iso != "" && sum != ""
	})
	if iso == "" {
		return "", "", fmt.Errorf("%s: no asset matching %s", repo, isoRe)
	}
	return iso, sum, nil
}

// ghISOsha is ghISO plus a sibling checksum asset (e.g. .iso.sha256 or
// sha256sum.txt); the checksum returned is the digest inside the asset.
func ghISOsha(repo, isoRe, sumRe string) (string, string, error) {
	iso, sum, err := ghMatchAssets(repo, isoRe, sumRe)
	if err != nil {
		return "", "", err
	}
	if sum != "" {
		sum = sumAt(sum)
	}
	return iso, sum, nil
}

// ghISOsums is ghISOsha for manifest checksum assets (SHA256SUMS): the
// sha is extracted for the specific matched ISO filename.
func ghISOsums(repo, isoRe, sumRe string) (string, string, error) {
	iso, sums, err := ghMatchAssets(repo, isoRe, sumRe)
	if err != nil {
		return "", "", err
	}
	if sums == "" {
		return iso, "", nil
	}
	b, err := fetchString(sums)
	if err != nil {
		return iso, "", nil
	}
	recordSumSource(sums)
	return iso, sumForISO(b, iso[strings.LastIndex(iso, "/")+1:]), nil
}

// ghLatestTag returns the tag_name of a repo's latest stable release.
func ghLatestTag(repo string) (string, error) {
	body, err := fetchString("https://api.github.com/repos/" + repo + "/releases/latest")
	if err != nil {
		return "", err
	}
	m := matchAll(body, `"tag_name": ?"([^"]+)"`)
	if len(m) == 0 {
		return "", fmt.Errorf("%s: no latest tag", repo)
	}
	return m[0], nil
}

// ghReleaseTags lists a repo's recent release tags, newest first.
func ghReleaseTags(repo string) []string {
	body, err := fetchString("https://api.github.com/repos/" + repo + "/releases?per_page=20")
	if err != nil {
		return nil
	}
	return matchAll(body, `"tag_name": ?"([^"]+)"`)
}

// indexISO fetches a directory-index/page and returns the version-sorted
// greatest href/filename matching re, joined onto base.
func indexISO(base, re string) (string, string, error) {
	body, err := fetchString(base)
	if err != nil {
		return "", "", err
	}
	iso := latestMatch(body, re)
	if iso == "" {
		return "", "", fmt.Errorf("no iso matching %s in %s", re, base)
	}
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(iso, "/"), "", nil
}

// latestDir returns the version-sorted greatest subdirectory of base
// matching re (e.g. release folders on a mirror). The match is anchored
// to `href="...name/"` so stray numbers in page text (years, sizes)
// are never mistaken for directories.
func latestDir(base, re string) (string, error) {
	body, err := fetchString(base)
	if err != nil {
		return "", err
	}
	var best string
	for _, m := range regexp.MustCompile(`href="[^"]*?/?(`+re+`)/"`).FindAllStringSubmatch(body, -1) {
		if best == "" || versionLess(best, m[1]) {
			best = m[1]
		}
	}
	if best == "" {
		return "", fmt.Errorf("no dir matching %s in %s", re, base)
	}
	return strings.TrimRight(base, "/") + "/" + strings.Trim(best, "/"), nil
}

// dirsMatching returns every subdirectory of base matching re,
// greatest version first, deduplicated. Unlike latestDir it exposes
// the whole candidate set so a resolver can fall through when the
// newest dir is an empty stub (opencloudos snapshot dirs).
func dirsMatching(base, re string) ([]string, error) {
	body, err := fetchString(base)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, m := range regexp.MustCompile(`href="[^"]*?/?(` + re + `)/"`).FindAllStringSubmatch(body, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	sort.Slice(out, func(i, j int) bool { return versionLess(out[j], out[i]) })
	return out, nil
}

// sfLatest resolves a SourceForge project's newest uploaded artifact
// (files/latest/download redirect).
func sfLatest(project string) (string, string, error) {
	u, err := finalURL("https://sourceforge.net/projects/" + project + "/files/latest/download")
	return u, "", err
}

// sfISO lists a SourceForge files directory and returns a direct
// /download URL for the greatest match of re.
func sfISO(project, dir, re string) (string, string, error) {
	return sfISOat(fmt.Sprintf("https://sourceforge.net/projects/%s/files/%s", project, dir), re)
}

// sfISOat is sfISO on an already-resolved files URL (nested dirs).
func sfISOat(base, re string) (string, string, error) {
	iso, _, err := indexISO(base, re)
	if err != nil {
		return "", "", err
	}
	return strings.TrimRight(iso, "/") + "/download", "", nil
}

// sfLatestDir returns the newest "name"-listed subdirectory of a
// SourceForge files/ listing (version-sorted, trailing slash kept).
func sfLatestDir(project, sub, re string) (string, error) {
	base := fmt.Sprintf("https://sourceforge.net/projects/%s/files/%s", project, sub)
	body, err := fetchString(base)
	if err != nil {
		return "", err
	}
	var best string
	for _, m := range matchAll(body, `"name":"(`+re+`)"`) {
		if best == "" || versionLess(best, m) {
			best = m
		}
	}
	if best == "" {
		return "", fmt.Errorf("sf:%s: no dir matching %s", project, re)
	}
	return strings.TrimRight(base, "/") + "/" + url.PathEscape(best) + "/", nil
}

// indexISOsha is indexISO plus the "<file>.sha256" sidecar digest
// (Bandshed-style mirror layout).
func indexISOsha(base, re string) (string, string, error) {
	return indexISOsum(base, re, ".sha256")
}

// indexISOsum is indexISO plus a "<file><ext>" sidecar digest
// (e.g. .sha256, .md5).
func indexISOsum(base, re, ext string) (string, string, error) {
	u, _, err := indexISO(base, re)
	if err != nil {
		return "", "", err
	}
	return u, sumAt(u + ext), nil
}

// indexISOChain tries each index base in order and returns the first
// ISO+sidecar-hash resolution that succeeds — mirror failover for
// single-master hosts. A reachable-but-stale mirror that lacks the
// file also falls through, so chains prefer fresher listings later
// only when earlier ones cannot serve the request.
func indexISOChain(bases []string, re, sumExt string) (string, string, error) {
	var lastErr error
	for _, base := range bases {
		u, _, err := indexISO(base, re)
		if err != nil {
			lastErr = err
			continue
		}
		sha := ""
		if sumExt != "" {
			sha = sumAt(u + sumExt)
		}
		return u, sha, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("indexISOChain: no bases")
	}
	return "", "", lastErr
}

// indexISOsums is indexISO plus a digest lookup for the resolved file
// inside a multi-file sums manifest (SHA256SUMS, CHECKSUM, MANIFEST).
func indexISOsums(base, isoRe, sumsName string) (string, string, error) {
	u, _, err := indexISO(base, isoRe)
	if err != nil {
		return "", "", err
	}
	sha := ""
	sumURL := strings.TrimRight(base, "/") + "/" + sumsName
	if b, err := fetchString(sumURL); err == nil {
		recordSumSource(sumURL)
		sha = sumForISO(b, u[strings.LastIndex(u, "/")+1:])
	}
	return u, sha, nil
}

var hexRe = regexp.MustCompile(`^[a-fA-F0-9]{32}$|^[a-fA-F0-9]{40}$|^[a-fA-F0-9]{64}$|^[a-fA-F0-9]{128}$`)

// sumAt fetches a checksum file/URL and returns the image digest.
// Lines naming the payload ("<hex>  <file>" / BSD "SHA256 (<file>) =
// <hex>") win over a bare first-hex scan — PGP-signed .hash files
// (TurnKey) embed the signer key fingerprint before the real sums.
// sumSource records the checksum document URL fetched during the
// current resolution — the trust grader can then score the digest's
// origin instead of stopping at resolver-opaque C. Scrapes run
// sequentially; the mutex is belt-and-braces for parallel probes.
var sumSource struct {
	mu  sync.Mutex
	url string
}

func recordSumSource(u string) {
	sumSource.mu.Lock()
	sumSource.url = u
	sumSource.mu.Unlock()
}

func sumSourceURL() string {
	sumSource.mu.Lock()
	defer sumSource.mu.Unlock()
	return sumSource.url
}

func sumAt(u string) string {
	body, err := fetchString(u)
	if err != nil {
		return ""
	}
	recordSumSource(u)
	base := strings.TrimSuffix(path.Base(u), path.Ext(u))
	for _, l := range strings.Split(body, "\n") {
		if base == "" || !strings.Contains(l, base) {
			continue
		}
		for _, f := range strings.Fields(l) {
			f = strings.Trim(f, "()= \t")
			if hexRe.MatchString(f) {
				return strings.ToLower(f)
			}
		}
	}
	return regexp.MustCompile(`[a-fA-F0-9]{128}|[a-fA-F0-9]{64}|[a-fA-F0-9]{40}|[a-fA-F0-9]{32}`).FindString(body)
}

// sumForISO finds iso's digest inside a sums manifest body; supports
// "<hex> <name>" and BSD-style "SHA256 (<name>) = <hex>" lines.
func sumForISO(body, iso string) string {
	for _, l := range strings.Split(body, "\n") {
		if !strings.Contains(l, iso) {
			continue
		}
		for _, f := range strings.Fields(l) {
			f = strings.Trim(f, "()= \t")
			if hexRe.MatchString(f) {
				return strings.ToLower(f)
			}
		}
	}
	return ""
}

// sparkyArchive resolves a sparkylinux ISO on archive.org — the
// project mirrors its 8.4 x86_64 set there, off the SourceForge CDN.
// Returns the direct file URL plus the sha256 from the per-ISO
// allsums manifest; error means "not mirrored, use SourceForge".
func sparkyArchive(release, edition string) (string, string, error) {
	iso := fmt.Sprintf("sparkylinux-%s-x86_64-%s.iso", release, edition)
	base := "https://archive.org/download/sparkylinux/"
	sumsURL := base + iso + ".allsums.txt"
	sums, err := fetchString(sumsURL)
	if err != nil {
		return "", "", err
	}
	recordSumSource(sumsURL)
	sha := ""
	in256 := false
	for _, l := range strings.Split(sums, "\n") {
		if strings.HasPrefix(l, "# sha256sum") {
			in256 = true
			continue
		}
		if strings.HasPrefix(l, "#") {
			in256 = false
		}
		if !in256 || !strings.Contains(l, iso) {
			continue
		}
		for _, f := range strings.Fields(l) {
			if len(f) == 64 && hexRe.MatchString(f) {
				sha = strings.ToLower(f)
			}
		}
	}
	if sha == "" {
		return "", "", fmt.Errorf("sparkyArchive: no sha256 for %s", iso)
	}
	return base + iso, sha, nil
}

// errScrapeSkip marks an OS name outside a sub-resolver's mechanism
// group; the dispatcher tries the next group on errors.Is match.
var errScrapeSkip = errors.New("scrape: unhandled family")

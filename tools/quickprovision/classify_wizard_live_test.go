package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestClassifyWizardLive(t *testing.T) {
	paths, _ := filepath.Glob("/wiz/*.ppm")
	_ = paths
	for _, p := range os.Args {
		_ = p
	}
	dir := os.Getenv("WIZDIR")
	if dir == "" {
		t.Skip("WIZDIR not set")
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		b, err := os.ReadFile(dir + "/" + e.Name())
		if err != nil {
			continue
		}
		w, h, _, _ := ppmInfo(b)
		step := classifyWizard(b)
		fmt.Printf("LIVE %-28s %dx%d step=%d textRows=%d listRows=%d prog=%v\n",
			e.Name(), w, h, step, ppmTextEdges(b), countListRows(b, w, h), hasProgressBar(b, w, h))
	}
}

package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// assetRef matches the src/href of every built asset the SPA shell loads.
var assetRef = regexp.MustCompile(`(?:src|href)="/(assets/[^"?#]+)"`)

// TestShellReferencesOnlyEmbeddedAssets catches a real Vite build of
// dist/index.html committed in place of the placeholder (#0195). On a clean
// checkout the hashed dist/assets/* are gitignored, so a committed build's
// asset references point at files that are not embedded and the SPA cannot
// load. After a local `npm run build` the assets exist and this still passes.
func TestShellReferencesOnlyEmbeddedAssets(t *testing.T) {
	dist := DistFS()
	shell, err := fs.ReadFile(dist, "index.html")
	if err != nil {
		t.Fatalf("reading the embedded index.html: %v", err)
	}
	for _, m := range assetRef.FindAllStringSubmatch(string(shell), -1) {
		if _, err := fs.Stat(dist, m[1]); err != nil {
			t.Errorf("index.html references /%s, which is not embedded. "+
				"Was a real build of web/dist/index.html committed? Restore the placeholder: "+
				"git show d5aba5e:web/dist/index.html > web/dist/index.html (the #0038 placeholder), or run npm run build before go build", m[1])
		}
	}
	if strings.TrimSpace(string(shell)) == "" {
		t.Error("embedded index.html is empty")
	}
}

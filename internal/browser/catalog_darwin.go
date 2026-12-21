//go:build darwin

package browser

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

var darwinBrowsers = []browserSpec{
	{ID: "safari", Name: "Safari", Engine: engineWebKit},
	{ID: "chrome", Name: "Chrome", Engine: engineChromium, RelPath: "Google/Chrome",
		Labels: []safeStorageLabel{{"Chrome Safe Storage", "Chrome"}}},
	{ID: "edge", Name: "Microsoft Edge", Engine: engineChromium, RelPath: "Microsoft Edge",
		Labels: []safeStorageLabel{{"Microsoft Edge Safe Storage", "Microsoft Edge"}}},
	{ID: "brave", Name: "Brave", Engine: engineChromium, RelPath: "BraveSoftware/Brave-Browser",
		Labels: []safeStorageLabel{{"Brave Safe Storage", "Brave"}}},
	{ID: "arc", Name: "Arc", Engine: engineChromium, RelPath: "Arc/User Data",
		Labels: []safeStorageLabel{{"Arc Safe Storage", "Arc"}}},
	{ID: "dia", Name: "Dia", Engine: engineChromium, RelPath: "Dia/User Data",
		Labels: []safeStorageLabel{{"Dia Safe Storage", "Dia"}}},
	{ID: "chatgptAtlas", Name: "ChatGPT Atlas", Engine: engineChromium, RelPath: "com.openai.atlas/browser-data/host",
		Labels: []safeStorageLabel{
			{"ChatGPT Atlas Safe Storage", "ChatGPT Atlas"},
			{"ChatGPT Atlas Safe Storage", "com.openai.atlas"},
			{"com.openai.atlas Safe Storage", "com.openai.atlas"},
		}},
	{ID: "chromium", Name: "Chromium", Engine: engineChromium, RelPath: "Chromium",
		Labels: []safeStorageLabel{{"Chromium Safe Storage", "Chromium"}}},
	{ID: "helium", Name: "Helium", Engine: engineChromium, RelPath: "net.imput.helium",
		Labels: []safeStorageLabel{
			{"Helium Storage Key", "Helium"},
			{"Helium Safe Storage", "Helium"},
			{"net.imput.helium Safe Storage", "net.imput.helium"},
		}},
	{ID: "vivaldi", Name: "Vivaldi", Engine: engineChromium, RelPath: "Vivaldi",
		Labels: []safeStorageLabel{{"Vivaldi Safe Storage", "Vivaldi"}}},
	{ID: "yandex", Name: "Yandex Browser", Engine: engineChromium, RelPath: "Yandex/YandexBrowser",
		Labels: []safeStorageLabel{{"Yandex Safe Storage", "Yandex"}}},
	{ID: "firefox", Name: "Firefox", Engine: engineGecko, RelPath: "Firefox/Profiles"},
	{ID: "zen", Name: "Zen", Engine: engineGecko, RelPath: "zen/Profiles"},
	{ID: "chromeBeta", Name: "Chrome Beta", Engine: engineChromium, RelPath: "Google/Chrome Beta",
		Labels: []safeStorageLabel{{"Chrome Safe Storage", "Chrome"}}},
	{ID: "chromeCanary", Name: "Chrome Canary", Engine: engineChromium, RelPath: "Google/Chrome Canary",
		Labels: []safeStorageLabel{{"Chrome Safe Storage", "Chrome"}}},
	{ID: "chromeDev", Name: "Chrome Dev", Engine: engineChromium, RelPath: "Google/Chrome Dev",
		Labels: []safeStorageLabel{{"Chrome Safe Storage", "Chrome"}}},
	{ID: "arcBeta", Name: "Arc Beta", Engine: engineChromium, RelPath: "Arc Beta/User Data",
		Labels: []safeStorageLabel{{"Arc Safe Storage", "Arc Beta"}}},
	{ID: "arcCanary", Name: "Arc Canary", Engine: engineChromium, RelPath: "Arc Canary/User Data",
		Labels: []safeStorageLabel{{"Arc Safe Storage", "Arc Canary"}}},
	{ID: "braveBeta", Name: "Brave Beta", Engine: engineChromium, RelPath: "BraveSoftware/Brave-Browser-Beta",
		Labels: []safeStorageLabel{{"Brave Safe Storage", "Brave"}}},
	{ID: "braveNightly", Name: "Brave Nightly", Engine: engineChromium, RelPath: "BraveSoftware/Brave-Browser-Nightly",
		Labels: []safeStorageLabel{{"Brave Safe Storage", "Brave"}}},
	{ID: "braveOrigin", Name: "Brave Origin", Engine: engineChromium, RelPath: "BraveSoftware/Brave-Origin",
		Labels: []safeStorageLabel{{"Brave Safe Storage", "Brave"}}},
	{ID: "edgeBeta", Name: "Microsoft Edge Beta", Engine: engineChromium, RelPath: "Microsoft Edge Beta",
		Labels: []safeStorageLabel{{"Microsoft Edge Safe Storage", "Microsoft Edge"}}},
	{ID: "edgeCanary", Name: "Microsoft Edge Canary", Engine: engineChromium, RelPath: "Microsoft Edge Canary",
		Labels: []safeStorageLabel{{"Microsoft Edge Safe Storage", "Microsoft Edge"}}},
	{ID: "comet", Name: "Comet", Engine: engineChromium, RelPath: "Comet",
		Labels: []safeStorageLabel{{"Comet Safe Storage", "Comet"}}},
	{ID: "aside", Name: "Aside", Engine: engineChromium, RelPath: "Aside",
		Labels: []safeStorageLabel{{"Aside Safe Storage", "Aside"}}},
	{ID: "opera", Name: "Opera", Engine: engineChromium, RelPath: "com.operasoftware.Opera",
		Labels: []safeStorageLabel{{"Opera Safe Storage", "Opera"}}},
	{ID: "operaNeon", Name: "Opera Neon", Engine: engineChromium, RelPath: "com.operasoftware.OperaNeon",
		Labels: []safeStorageLabel{{"Opera Safe Storage", "Opera"}}},
}

func defaultHomeDirs() []string {
	home, _ := os.UserHomeDir()
	return uniqueStrings([]string{home, os.Getenv("HOME")})
}

func platformRoots(homes []string, customHomes bool) []browserRoot {
	var roots []browserRoot
	for _, home := range homes {
		appSupport := filepath.Join(home, "Library", "Application Support")
		for _, spec := range darwinBrowsers {
			dir := ""
			if spec.RelPath != "" {
				dir = filepath.Join(appSupport, spec.RelPath)
			}
			if !customHomes && spec.Engine != engineWebKit {
				if _, err := os.Stat(dir); err != nil && !errors.Is(err, os.ErrPermission) {
					continue
				}
			}
			roots = append(roots, browserRoot{Spec: spec, Dir: dir})
		}
	}
	return roots
}

func safariCookieFiles(homes []string) ([]string, error) {
	var out []string
	var denied error
	add := func(path string) {
		if !slices.Contains(out, path) {
			out = append(out, path)
		}
	}
	for _, home := range homes {
		add(filepath.Join(home, "Library", "Cookies", "Cookies.binarycookies"))
		add(filepath.Join(home, "Library", "Containers", "com.apple.Safari", "Data", "Library", "Cookies", "Cookies.binarycookies"))
		for _, root := range []string{
			filepath.Join(home, "Library", "Containers", "com.apple.Safari", "Data", "Library", "WebKit", "WebsiteDataStore"),
			filepath.Join(home, "Library", "WebKit", "WebsiteDataStore"),
		} {
			err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					if errors.Is(err, os.ErrPermission) {
						denied = os.ErrPermission
					}
					return nil
				}
				if d.IsDir() && path != root {
					rel, relErr := filepath.Rel(root, path)
					if relErr == nil && strings.Count(rel, string(filepath.Separator)) >= 2 {
						return fs.SkipDir
					}
					return nil
				}
				if !d.IsDir() && d.Name() == "Cookies.binarycookies" {
					add(path)
				}
				return nil
			})
			if errors.Is(err, os.ErrPermission) {
				denied = os.ErrPermission
			}
		}
	}
	return out, denied
}

//go:build linux

package browser

import (
	"os"
	"path/filepath"
)

var linuxChromiumBrowsers = []browserSpec{
	{ID: "chrome", Name: "Chrome", Engine: engineChromium, RelPath: "google-chrome", AppName: "chrome"},
	{ID: "edge", Name: "Microsoft Edge", Engine: engineChromium, RelPath: "microsoft-edge", AppName: "microsoft-edge"},
	{ID: "brave", Name: "Brave", Engine: engineChromium, RelPath: "BraveSoftware/Brave-Browser", AppName: "brave"},
	{ID: "chromium", Name: "Chromium", Engine: engineChromium, RelPath: "chromium", AppName: "chromium"},
	{ID: "vivaldi", Name: "Vivaldi", Engine: engineChromium, RelPath: "vivaldi", AppName: "vivaldi"},
	{ID: "opera", Name: "Opera", Engine: engineChromium, RelPath: "opera", AppName: "opera"},
	{ID: "chromeBeta", Name: "Chrome Beta", Engine: engineChromium, RelPath: "google-chrome-beta", AppName: "chrome"},
	{ID: "chromeUnstable", Name: "Chrome Unstable", Engine: engineChromium, RelPath: "google-chrome-unstable", AppName: "chrome"},
}

func defaultHomeDirs() []string {
	home, _ := os.UserHomeDir()
	return uniqueStrings([]string{home, os.Getenv("HOME")})
}

func platformRoots(homes []string, customHomes bool) []browserRoot {
	var roots []browserRoot
	xdg := os.Getenv("XDG_CONFIG_HOME")
	for _, home := range homes {
		configDirs := []string{filepath.Join(home, ".config")}
		if !customHomes && xdg != "" && filepath.IsAbs(xdg) {
			configDirs = uniqueStrings([]string{xdg, configDirs[0]})
		}
		for _, cfg := range configDirs {
			for _, spec := range linuxChromiumBrowsers {
				roots = append(roots, browserRoot{Spec: spec, Dir: filepath.Join(cfg, spec.RelPath)})
			}
		}
		roots = append(roots,
			browserRoot{Spec: browserSpec{ID: "firefox", Name: "Firefox", Engine: engineGecko}, Dir: filepath.Join(home, ".mozilla", "firefox")},
			browserRoot{Spec: browserSpec{ID: "firefoxSnap", Name: "Firefox", Engine: engineGecko}, Dir: filepath.Join(home, "snap", "firefox", "common", ".mozilla", "firefox")},
			browserRoot{Spec: browserSpec{ID: "firefoxFlatpak", Name: "Firefox", Engine: engineGecko}, Dir: filepath.Join(home, ".var", "app", "org.mozilla.firefox", ".mozilla", "firefox")},
			browserRoot{Spec: browserSpec{ID: "zen", Name: "Zen", Engine: engineGecko}, Dir: filepath.Join(home, ".zen")},
		)
	}
	return roots
}

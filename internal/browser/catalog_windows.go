//go:build windows

package browser

import (
	"os"
	"path/filepath"
)

var windowsLocalChromiumBrowsers = []browserSpec{
	{ID: "chrome", Name: "Chrome", Engine: engineChromium, RelPath: filepath.Join("Google", "Chrome", "User Data")},
	{ID: "edge", Name: "Microsoft Edge", Engine: engineChromium, RelPath: filepath.Join("Microsoft", "Edge", "User Data")},
	{ID: "brave", Name: "Brave", Engine: engineChromium, RelPath: filepath.Join("BraveSoftware", "Brave-Browser", "User Data")},
	{ID: "chromium", Name: "Chromium", Engine: engineChromium, RelPath: filepath.Join("Chromium", "User Data")},
	{ID: "vivaldi", Name: "Vivaldi", Engine: engineChromium, RelPath: filepath.Join("Vivaldi", "User Data")},
	{ID: "arc", Name: "Arc", Engine: engineChromium, RelPath: filepath.Join("Packages", "TheBrowserCompany.Arc_ttt1ap7aakyb4", "LocalCache", "Local", "Arc", "User Data")},
}

var windowsRoamingChromiumBrowsers = []browserSpec{
	{ID: "opera", Name: "Opera", Engine: engineChromium, RelPath: filepath.Join("Opera Software", "Opera Stable")},
}

func defaultHomeDirs() []string {
	home, _ := os.UserHomeDir()
	return uniqueStrings([]string{home, os.Getenv("USERPROFILE")})
}

func platformRoots(homes []string, customHomes bool) []browserRoot {
	var roots []browserRoot
	for _, home := range homes {
		localAppData := filepath.Join(home, "AppData", "Local")
		roamingAppData := filepath.Join(home, "AppData", "Roaming")
		if !customHomes {
			if v := os.Getenv("LOCALAPPDATA"); v != "" {
				localAppData = v
			}
			if v := os.Getenv("APPDATA"); v != "" {
				roamingAppData = v
			}
		}
		for _, spec := range windowsLocalChromiumBrowsers {
			roots = append(roots, browserRoot{Spec: spec, Dir: filepath.Join(localAppData, spec.RelPath)})
		}
		for _, spec := range windowsRoamingChromiumBrowsers {
			roots = append(roots, browserRoot{Spec: spec, Dir: filepath.Join(roamingAppData, spec.RelPath)})
		}
		roots = append(roots,
			browserRoot{Spec: browserSpec{ID: "firefox", Name: "Firefox", Engine: engineGecko}, Dir: filepath.Join(roamingAppData, "Mozilla", "Firefox", "Profiles")},
			browserRoot{Spec: browserSpec{ID: "zen", Name: "Zen", Engine: engineGecko}, Dir: filepath.Join(roamingAppData, "zen", "Profiles")},
		)
	}
	return roots
}

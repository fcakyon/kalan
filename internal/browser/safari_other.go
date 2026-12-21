//go:build !darwin

package browser

func safariCookieFiles(_ []string) ([]string, error) {
	return nil, nil
}

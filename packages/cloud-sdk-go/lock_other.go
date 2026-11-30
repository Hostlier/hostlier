//go:build !linux && !darwin

package cloudsdk

import "errors"

func lockInstance(string) (func(), error) {
	return nil, errors.New("Hostlier SDK instance mutations require Linux or macOS file locking")
}

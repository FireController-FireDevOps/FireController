//go:build !unix

package main

import "errors"

func lockState(string) (func(), error) {
	return nil, errors.New("host wake requires a Unix or WSL host")
}

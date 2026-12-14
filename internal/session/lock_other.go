//go:build !unix && !windows

package session

func lockSessionDir(string) (func(), error) {
	return func() {}, nil
}

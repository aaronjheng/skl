package layout

import (
	"os"
)

func homeDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", errNoHome
	}

	return home, nil
}

func configEnv(key string) string {
	return os.Getenv(key)
}

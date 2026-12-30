package util

import (
	"log"
	"os"
	"path/filepath"

	"github.com/joho/godotenv"
)

func LoadEnvFile() {
	// Сначала пытаемся загрузить стандартный .env
	if err := godotenv.Load(".env"); err != nil {
		// Если нет, загружаем .env.integration (для облачной БД)
		if errI := godotenv.Load(".env.integration"); errI != nil {
			log.Println("⚠️ Файлы .env или .env.integration не найдены")
		}
	}
}

func loadFromPar() (string, error) {

	path, err := os.Getwd()
	if err != nil {
		return "", err
	}

	for {
		possible := filepath.Join(path, ".env")
		if _, err := os.Stat(possible); err == nil {
			return possible, nil
		}

		parent := filepath.Dir(path)

		if path == parent {
			return "", os.ErrNotExist
		}

		path = parent
	}
}

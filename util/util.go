package util

import (
	"log"
	"os"
	"path/filepath"

	"github.com/joho/godotenv"
)

func LoadEnvFile() {

	path, err := loadFromPar()
	if err != nil {

		if err := godotenv.Load(".env.integration"); err != nil {
			log.Println("Предупреждение: файлы .env и .env.integration не найдены")
		} else {
			log.Println("Загружены переменные из .env.integration (Облачная БД)")
		}

	}

	godotenv.Load(path)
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

package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// Config хранит все настройки, полученные из .env
type Config struct {
	VMName        string
	Zone          string
	SubnetName    string
	SecurityGroup string
	SSHKeyPath    string

	DBUser     string
	DBPassword string
	DBName     string
	DBPort     string
	RedisPort  string
}

// Структура для парсинга JSON от Yandex Cloud
type YCInstance struct {
	NetworkInterfaces []struct {
		PrimaryV4Address struct {
			OneToOneNat struct {
				Address string `json:"address"`
			} `json:"one_to_one_nat"`
		} `json:"primary_v4_address"`
	} `json:"network_interfaces"`
}

func main() {
	cfg := loadConfig()

	if len(os.Args) < 2 {
		fmt.Println("Использование: go run main.go [create|delete]")
		os.Exit(1)
	}

	switch os.Args[1] {
	case "create":
		createVM(cfg)
	case "delete":
		deleteVM(cfg)
	default:
		fmt.Println("Неизвестная команда. Используйте 'create' или 'delete'.")
		os.Exit(1)
	}
}

func loadConfig() *Config {
	// Загружаем .env (если файла нет, просто игнорируем ошибку)
	if err := godotenv.Load(); err != nil {
		fmt.Println("⚠️ Файл .env не найден, используются значения по умолчанию или переменные окружения.")
	}

	// Функция-хелпер для чтения переменной с дефолтным значением
	getEnv := func(key, fallback string) string {
		if value, exists := os.LookupEnv(key); exists && value != "" {
			return value
		}
		return fallback
	}

	// Расширяем путь к SSH-ключу (заменяем ~ на домашнюю директорию)
	home, _ := os.UserHomeDir()
	sshPath := getEnv("YC_SSH_KEY_PATH", "~/.ssh/id_rsa.pub")
	if strings.HasPrefix(sshPath, "~/") {
		sshPath = filepath.Join(home, sshPath[2:])
	}

	return &Config{
		VMName:        getEnv("YC_VM_NAME", "debug-db-vm"),
		Zone:          getEnv("YC_ZONE", "ru-central1-a"),
		SubnetName:    getEnv("YC_SUBNET_NAME", "default-ru-central1-a"),
		SecurityGroup: getEnv("YC_SECURITY_GROUP", ""),
		SSHKeyPath:    sshPath,

		DBUser:     getEnv("DB_USER", "test"),
		DBPassword: getEnv("DB_PASSWORD", "test"),
		DBName:     getEnv("DB_NAME", "user-service"),
		DBPort:     getEnv("DB_PORT", "5432"),
		RedisPort:  getEnv("REDIS_PORT", "6379"),
	}
}

func createVM(cfg *Config) {
	fmt.Printf("Создание ВМ '%s'...\n", cfg.VMName)

	// Формируем cloud-init YAML, подставляя переменные
	cloudInitYaml := fmt.Sprintf(`#cloud-config
package_update: true
packages:
  - docker.io
  - docker-compose-v2

runcmd:
  - mkdir -p /opt/databases
  - |
    cat <<EOF > /opt/databases/docker-compose.yml
    version: '3.8'
    services:
      postgres:
        image: postgres:18-alpine
        environment:
          POSTGRES_USER: %s
          POSTGRES_PASSWORD: %s
          POSTGRES_DB: %s
        ports:
          - "%s:%s"
      redis:
        image: redis:7-alpine
        ports:
          - "%s:%s"
    EOF
  - cd /opt/databases && docker compose up -d
`, cfg.DBUser, cfg.DBPassword, cfg.DBName, cfg.DBPort, cfg.DBPort, cfg.RedisPort, cfg.RedisPort)

	// 1. Записываем cloud-init во временный файл
	tempDir := os.TempDir()
	cloudInitFile := filepath.Join(tempDir, "cloud-init.yaml")
	if err := os.WriteFile(cloudInitFile, []byte(cloudInitYaml), 0644); err != nil {
		log.Fatalf("Ошибка записи cloud-init: %v", err)
	}
	defer os.Remove(cloudInitFile)

	// 2. Формируем аргументы для yc
	networkInterface := fmt.Sprintf("subnet-name=%s,nat-ip-version=ipv4", cfg.SubnetName)
	if cfg.SecurityGroup != "" {
		networkInterface += fmt.Sprintf(",security-group-ids=%s", cfg.SecurityGroup)
	}

	args := []string{
		"--memory", "4G",
		"--cores", "2",
		"--core-fraction", "50",
		"compute", "instance", "create", cfg.VMName,
		"--zone", cfg.Zone,
		"--network-interface", networkInterface,
		"--metadata-from-file", fmt.Sprintf("user-data=%s", cloudInitFile),
		"--preemptible",
		"--create-boot-disk", "image-folder-id=standard-images,image-family=ubuntu-2204-lts,size=10,type=network-hdd",
	}

	// Добавляем SSH-ключ, если файл существует
	if _, err := os.Stat(cfg.SSHKeyPath); err == nil {
		keyData, _ := os.ReadFile(cfg.SSHKeyPath)
		args = append(args, "--metadata", fmt.Sprintf("ssh-keys=ubuntu:%s", strings.TrimSpace(string(keyData))))
	} else {
		fmt.Printf("⚠️ SSH-ключ не найден по пути %s. ВМ будет создана без SSH-доступа.\n", cfg.SSHKeyPath)
	}

	// 3. Выполняем команду
	cmd := exec.Command("yc", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		log.Fatalf("❌ Ошибка при создании ВМ: %v", err)
	}

	// 4. Ждем и получаем IP-адрес
	fmt.Println("⏳ Ожидание получения публичного IP-адреса...")
	var ip string
	for i := 0; i < 20; i++ {
		time.Sleep(5 * time.Second)

		out, err := exec.Command("yc", "compute", "instance", "get", cfg.VMName, "--format", "json").Output()
		if err != nil {
			continue
		}

		var instance YCInstance
		if err := json.Unmarshal(out, &instance); err != nil {
			continue
		}

		if len(instance.NetworkInterfaces) > 0 && instance.NetworkInterfaces[0].PrimaryV4Address.OneToOneNat.Address != "" {
			ip = instance.NetworkInterfaces[0].PrimaryV4Address.OneToOneNat.Address
			break
		}
	}

	if ip != "" {
		integrationEnv := fmt.Sprintf(`DB_HOST=%s
										DB_PORT=%s
										DB_USER=%s
										DB_PASS=%s
										DB_NAME=%s
										RD_HOST=%s
										RD_PORT=%s
										RD_PASS=
										RD_DB_NUM=0
										`, ip, cfg.DBPort, cfg.DBUser, cfg.DBPassword, cfg.DBName, ip, cfg.RedisPort)

		if err := os.WriteFile(".env.integration", []byte(integrationEnv), 0644); err != nil {
			fmt.Printf("⚠️ Не удалось записать .env.integration: %v\n", err)
		} else {
			fmt.Println("📄 Создан файл .env.integration для отладки в VS Code.")

			// Ждем до 3 минут, пока облако установит Docker и поднимет Postgres
			if err := waitForPort(ip, cfg.DBPort, 3*time.Minute); err != nil {
				log.Fatalf("❌ База данных так и не запустилась: %v", err)
			}

			// запуск миграций
			runMigrations(cfg, ip)
		}
	} else {
		fmt.Println("⚠️ Не удалось получить IP-адрес. Проверьте статус ВМ в консоли Yandex Cloud.")
	}
}

func deleteVM(cfg *Config) {
	fmt.Printf("Поиск ВМ '%s'...\n", cfg.VMName)

	// Проверяем, существует ли ВМ
	checkCmd := exec.Command("yc", "compute", "instance", "get", cfg.VMName)
	if err := checkCmd.Run(); err != nil {
		fmt.Printf("ℹ️ ВМ с именем '%s' не найдена.\n", cfg.VMName)
		return
	}

	fmt.Printf("🗑️ Удаление ВМ '%s'...\n", cfg.VMName)
	deleteCmd := exec.Command("yc", "compute", "instance", "delete", cfg.VMName)
	deleteCmd.Stdout = os.Stdout
	deleteCmd.Stderr = os.Stderr

	if err := deleteCmd.Run(); err != nil {
		log.Fatalf("❌ Ошибка при удалении ВМ: %v", err)
	}

	fmt.Println("✅ ВМ успешно удалена.")
}

// Добавь эту функцию в cmd/debug_ya_vm/main.go
func runMigrations(cfg *Config, ip string) {
	fmt.Println("⏳ Применение миграций к удаленной базе данных...")

	// Запускаем go run ./cmd/migrate
	cmd := exec.Command("go", "run", "./cmd/migrate")

	// Передаем ему переменные окружения, чтобы он подключился к облачной БД
	cmd.Env = append(os.Environ(),
		fmt.Sprintf("DB_HOST=%s", ip),
		fmt.Sprintf("DB_PORT=%s", cfg.DBPort),
		fmt.Sprintf("DB_USER=%s", cfg.DBUser),
		fmt.Sprintf("DB_PASS=%s", cfg.DBPassword), // В твоем config.go это поле называется DB_PASS
		fmt.Sprintf("DB_NAME=%s", cfg.DBName),
		fmt.Sprintf("RD_HOST=%s", ip),
		fmt.Sprintf("RD_PORT=%s", cfg.RedisPort),
		"LOG_LEVEL=debug",
	)

	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		log.Fatalf("❌ Ошибка при применении миграций: %v", err)
	}

	fmt.Println("✅ Миграции успешно применены!")
}

// waitForPort ждет, пока порт на удаленном хосте станет доступен
func waitForPort(host, port string, timeout time.Duration) error {
	address := net.JoinHostPort(host, port)
	deadline := time.Now().Add(timeout)

	fmt.Printf("⏳ Ожидание готовности базы данных на %s...\n", address)

	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", address, 2*time.Second)
		if err == nil {
			conn.Close()
			fmt.Println("✅ Порт базы данных открыт!")
			return nil
		}
		time.Sleep(3 * time.Second)
	}

	return fmt.Errorf("таймаут ожидания порта %s", address)
}

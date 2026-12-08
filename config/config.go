package config

import (
	"context"
	"encoding/base64"
	"fmt"
	"log"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"

	"github.com/caarlos0/env/v11"
	_ "github.com/joho/godotenv/autoload"
	"github.com/knadh/koanf"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/file"
)

type ConfigManager struct {
	rm       sync.RWMutex
	currSet  *os.File
	cnf      atomic.Pointer[Config]
	kn       *koanf.Koanf
	listener map[string][]func(ctx context.Context, option any)
}

type Config struct {
	Port         int            `yaml:"port" env:"PORT" koanf:"port" hot:"false"`
	SettingsPort int            `yaml:"setport" env:"SET_PORT" koanf:"set.port" hot:"false"`
	LogLevel     string         `yaml:"log_level" env:"LOG_LEVEL" koanf:"log.level" hot:"true"`
	DataBaseConf DataBaseConfig `yaml:"data_base_config" envPrefix:"DB_"`
	RedisConf    RedisConfig    `yaml:"redis_config" envPrefix:"RD_"`
	TokenConf    TokensConfig   `envPrefix:"TK_"`
	GRPCConf     GRPCConfig     `envPrefix:"GRPC_"`
}

type DataBaseConfig struct {
	User     string `yaml:"user" env:"USER" koanf:"data_base_config.user" hot:"false"`
	Password string `yaml:"password" env:"PASS" koanf:"data_base_config.pass" hot:"false"`
	DataBase string `yaml:"name" env:"NAME" koanf:"data_base_config.name" hot:"false"`
	Host     string `yaml:"host" env:"HOST" koanf:"data_base_config.host" hot:"false"`
	Port     string `yaml:"port" env:"PORT" koanf:"data_base_config.port" hot:"false"`
	MaxConn  int    `yaml:"max_conn" env:"MAX_CONN" koanf:"data_base_config.max_conn" hot:"true"`
	MinConn  int    `yaml:"min_conn" env:"MIN_CONN" koanf:"data_base_config.min_conn" hot:"true"`
}

type RedisConfig struct {
	Port            string `yaml:"port" env:"PORT" koanf:"redis_config.port" hot:"false"`
	Host            string `yaml:"host" env:"HOST" koanf:"redis_config.host" hot:"false"`
	Password        string `yaml:"pass" env:"PASS" koanf:"redis_config.pass" hot:"false"`
	DbNum           int    `yaml:"db" env:"DB_NUM" koanf:"redis_config.db" hot:"false"`
	PoolSize        int    `yaml:"poolsize" env:"POOLSIZE" koanf:"redis_config.poolsize" hot:"false"`
	MinIdleConn     int    `yaml:"min_idle_conn" env:"MIN_IDLE_CONN" koanf:"redis_config.min_idle_conn" hot:"true"`
	MaxIdleConn     int    `yaml:"max_idle_conn" env:"MAX_IDLE_CONN" koanf:"redis_config.max_idle_conn" hot:"true"`
	ConnMaxIdleTime int    `yaml:"conn_max_idle_time" env:"CONN_MAX_IDLE_TIME_MN" koanf:"redis_config.conn_max_idle_time" hot:"true"`
	ConnMaxLifetime int    `yaml:"conn_max_lifetime" env:"CONN_MAX_LIFETIME_MN" koanf:"redis_config.conn_max_lifetime" hot:"true"`
	DialTimeout     int    `yaml:"dial_timeout" env:"DIAL_TIMEOUT_SC" koanf:"redis_config.dial_timeout" hot:"true"`
	ReadTimeout     int    `yaml:"read_timeout" env:"READ_TIMEOUT_SC" koanf:"redis_config.read_timeout" hot:"true"`
	WriteTimeout    int    `yaml:"write_timeout" env:"WRITE_TIMEOUT_SC" koanf:"redis_config.write_timeout" hot:"true"`
	PoolTimeout     int    `yaml:"pool_timeout" env:"POOL_TIMEOUT_SC" koanf:"redis_config.pool_timeout" hot:"true"`
}

type TokensConfig struct {
	Access          string `env:"ACCESS"`
	Refresh         string `env:"REFRESH"`
	AccessLifeTime  int    `env:"ACCESS_LIFE_TIME"`
	RefreshLifeTime int    `env:"REFRESH_LIFE_TIME"`
	AccessBt        []byte
	RefreshBt       []byte
}

type GRPCConfig struct {
	Port int `env:"PORT"`
}

func NewConfigManager() *ConfigManager {
	return &ConfigManager{
		kn:       koanf.New("."),
		listener: make(map[string][]func(ctx context.Context, option any)),
	}
}

func (cm *ConfigManager) Init(ctx context.Context, configFile string) {

	cnf := setDefault()
	hasConfFile := false

	f := file.Provider(configFile)

	if err := cm.kn.Load(f, yaml.Parser()); err != nil {
		//fmt.Printf("Dont load config file err=%v\n", err)
	} else {
		hasConfFile = true
	}

	if hasConfFile {
		f.Watch(func(event interface{}, err error) {

			if err != nil {
				slog.Error("Watch config file error", "err", err)
				return
			}

			cm.kn = koanf.New(".")
			if err := cm.kn.Load(f, yaml.Parser()); err != nil {
				slog.Error("Error load config file", "err", err)
				return
			}

			cm.mergeChangesFromFile(ctx)
		})
	}

	if err := env.Parse(cnf); err != nil {
		slog.Error("Error parse env", "err", err)
	}

	if cnf.TokenConf.Access == "" || cnf.TokenConf.Refresh == "" {
		log.Fatalf("Token secrets must not be empty: access=%q, refresh=%q", cnf.TokenConf.Access, cnf.TokenConf.Refresh)
	}

	if cnf.TokenConf.Access == cnf.TokenConf.Refresh {
		log.Fatalf("Access and refresh token secrets must not be identical")
	}

	accessBt, err := base64.StdEncoding.DecodeString(cnf.TokenConf.Access)
	if err != nil {
		slog.Error("Failed parse access secret key", "err", err)
		log.Fatalf("Failed parse access secret key err:%v", err)
	}

	cnf.TokenConf.AccessBt = accessBt

	refreshBt, err := base64.StdEncoding.DecodeString(cnf.TokenConf.Refresh)
	if err != nil {
		slog.Error("Failed parse refresh secret key", "err", err)
		log.Fatalf("Failed parse refresh secret key err:%v", err)
	}

	cnf.TokenConf.RefreshBt = refreshBt

	cm.cnf.Store(cnf)
}

func (cm *ConfigManager) Get() *Config {
	return cm.cnf.Load()
}

func (cm *ConfigManager) Update(ctx context.Context, newCnf *Config) {

	oldCnf := cm.cnf.Swap(newCnf)

	if oldCnf.LogLevel != newCnf.LogLevel {
		cm.notify("log.level", ctx, newCnf.LogLevel)
	}

	if oldCnf.DataBaseConf.MaxConn != newCnf.DataBaseConf.MaxConn ||
		oldCnf.DataBaseConf.MinConn != newCnf.DataBaseConf.MinConn ||
		oldCnf.DataBaseConf.Host != newCnf.DataBaseConf.Host ||
		oldCnf.DataBaseConf.Port != newCnf.DataBaseConf.Port ||
		oldCnf.DataBaseConf.User != newCnf.DataBaseConf.User ||
		oldCnf.DataBaseConf.Password != newCnf.DataBaseConf.Password ||
		oldCnf.DataBaseConf.DataBase != newCnf.DataBaseConf.DataBase {
		cm.notify("data_base_config", ctx, newCnf.DataBaseConf)
	}

	if oldCnf.RedisConf.Port != newCnf.RedisConf.Port ||
		oldCnf.RedisConf.Host != newCnf.RedisConf.Host ||
		oldCnf.RedisConf.Password != newCnf.RedisConf.Password ||
		oldCnf.RedisConf.DbNum != newCnf.RedisConf.DbNum ||
		oldCnf.RedisConf.PoolSize != newCnf.RedisConf.PoolSize ||
		oldCnf.RedisConf.MinIdleConn != newCnf.RedisConf.MinIdleConn ||
		oldCnf.RedisConf.MaxIdleConn != newCnf.RedisConf.MaxIdleConn ||
		oldCnf.RedisConf.ConnMaxIdleTime != newCnf.RedisConf.ConnMaxIdleTime ||
		oldCnf.RedisConf.ConnMaxLifetime != newCnf.RedisConf.ConnMaxLifetime ||
		oldCnf.RedisConf.DialTimeout != newCnf.RedisConf.DialTimeout ||
		oldCnf.RedisConf.ReadTimeout != newCnf.RedisConf.ReadTimeout ||
		oldCnf.RedisConf.WriteTimeout != newCnf.RedisConf.WriteTimeout ||
		oldCnf.RedisConf.PoolTimeout != newCnf.RedisConf.PoolTimeout {
		cm.notify("redis_config", ctx, newCnf.RedisConf)
	}
}

func (cm *ConfigManager) OnChange(key string, fn func(ctx context.Context, opt any)) {

	cm.rm.Lock()
	defer cm.rm.Unlock()

	_, ok := cm.listener[key]
	if !ok {
		cm.listener[key] = make([]func(ctx context.Context, option any), 0)
	}

	cm.listener[key] = append(cm.listener[key], fn)
}

func (cm *ConfigManager) notify(key string, ctx context.Context, newValue any) {
	cm.rm.RLock()
	listeners, ok := cm.listener[key]
	cm.rm.RUnlock()

	if !ok {
		return
	}

	for _, fn := range listeners {
		go fn(ctx, newValue)
	}
}

func (cm *ConfigManager) mergeChangesFromFile(ctx context.Context) {

	currCnf := cm.cnf.Load()
	cnf := *currCnf
	cnf.LogLevel = cm.kn.String("log.level")
	cnf.DataBaseConf.MaxConn = cm.kn.Int("data_base_config.max_conn")
	cnf.DataBaseConf.MinConn = cm.kn.Int("data_base_config.min_conn")
	cnf.RedisConf.MinIdleConn = cm.kn.Int("redis_config.min_idle_conn")
	cnf.RedisConf.MaxIdleConn = cm.kn.Int("redis_config.max_idle_conn")
	cnf.RedisConf.ConnMaxIdleTime = cm.kn.Int("redis_config.conn_max_idle_time")
	cnf.RedisConf.ConnMaxLifetime = cm.kn.Int("redis_config.conn_max_lifetime")
	cnf.RedisConf.DialTimeout = cm.kn.Int("redis_config.dial_timeout")
	cnf.RedisConf.ReadTimeout = cm.kn.Int("redis_config.read_timeout")
	cnf.RedisConf.WriteTimeout = cm.kn.Int("redis_config.write_timeout")
	cnf.RedisConf.PoolTimeout = cm.kn.Int("redis_config.pool_timeout")
	cm.Update(ctx, &cnf)
}

func (dbc *DataBaseConfig) ToString() string {

	return fmt.Sprintf("user=%s password=%s host=%s port=%s dbname=%s pool_max_conns=%d pool_min_conns=%d",
		dbc.User, dbc.Password, dbc.Host, dbc.Port, dbc.DataBase, dbc.MaxConn, dbc.MinConn)
}

func setDefault() *Config {
	return &Config{
		Port:         8080,
		SettingsPort: 6060,
		LogLevel:     "info",
		DataBaseConf: DataBaseConfig{
			User:     "",
			Password: "",
			DataBase: "",
			Host:     "",
			Port:     "",
			MaxConn:  15,
			MinConn:  3,
		},
		RedisConf: RedisConfig{
			Port:            "",
			Host:            "",
			Password:        "",
			DbNum:           0,
			PoolSize:        20,
			MinIdleConn:     3,
			MaxIdleConn:     8,
			ConnMaxIdleTime: 35,
			ConnMaxLifetime: 60,
			DialTimeout:     5,
			ReadTimeout:     3,
			WriteTimeout:    3,
			PoolTimeout:     5,
		},
		TokenConf: TokensConfig{
			AccessLifeTime:  15,
			RefreshLifeTime: 10080,
		},
	}
}

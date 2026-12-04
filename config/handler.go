package config

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
)

type ChangeSettingsHandler struct {
	ctx context.Context
	cm  *ConfigManager
}

// POST admin/config json body {"key":"data"}
func (csh *ChangeSettingsHandler) CheckChangeSettings(w http.ResponseWriter, r *http.Request) {

	set := make(map[string]any)
	if err := json.NewDecoder(r.Body).Decode(&set); err != nil {
		slog.Warn("Failed change config in server", "err", err)
		http.Error(w, "failed convert body to json", http.StatusBadRequest)
		return
	}

	currCnf := csh.cm.Get()
	cnf := *currCnf
	for key, value := range set {
		switch key {
		case "log.level":
			cnf.LogLevel = value.(string)
		case "data_base_config.max_conn":
			cnf.DataBaseConf.MaxConn = int(value.(float64))
		case "data_base_config.min_conn":
			cnf.DataBaseConf.MinConn = int(value.(float64))
		case "data_base_config.host":
			cnf.DataBaseConf.Host = value.(string)
		case "data_base_config.port":
			cnf.DataBaseConf.Port = value.(string)
		case "data_base_config.user":
			cnf.DataBaseConf.User = value.(string)
		case "data_base_config.pass":
			cnf.DataBaseConf.Password = value.(string)
		case "data_base_config.name":
			cnf.DataBaseConf.DataBase = value.(string)
		case "redis_config.port":
			cnf.RedisConf.Port = value.(string)
		case "redis_config.host":
			cnf.RedisConf.Host = value.(string)
		case "redis_config.pass":
			cnf.RedisConf.Password = value.(string)
		case "redis_config.db":
			cnf.RedisConf.DbNum = int(value.(float64))
		case "redis_config.poolsize":
			cnf.RedisConf.PoolSize = int(value.(float64))
		case "redis_config.min_idle_conn":
			cnf.RedisConf.MinIdleConn = int(value.(float64))
		case "redis_config.max_idle_conn":
			cnf.RedisConf.MaxIdleConn = int(value.(float64))
		case "redis_config.conn_max_idle_time":
			cnf.RedisConf.ConnMaxIdleTime = int(value.(float64))
		case "redis_config.conn_max_lifetime":
			cnf.RedisConf.ConnMaxLifetime = int(value.(float64))
		case "redis_config.dial_timeout":
			cnf.RedisConf.DialTimeout = int(value.(float64))
		case "redis_config.read_timeout":
			cnf.RedisConf.ReadTimeout = int(value.(float64))
		case "redis_config.write_timeout":
			cnf.RedisConf.WriteTimeout = int(value.(float64))
		case "redis_config.pool_timeout":
			cnf.RedisConf.PoolTimeout = int(value.(float64))
		default:
			slog.Warn("Error changing settings via HTTP: unknown key", "key", key)
			http.Error(w, fmt.Sprintf("Error changing settings via HTTP: unknown key key=%v", key), http.StatusBadRequest)
			return
		}
	}

	csh.cm.Update(csh.ctx, &cnf)
}

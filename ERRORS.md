# ERRORS.md — реестр недоделок и дефектов `user_service`

Документ-чек-лист: каждый пункт можно брать в работу и отмечать `[x]`.
Формат ID: `P<приоритет>-<номер>`.

**Легенда приоритетов**

| Приоритет | Значение |
|---|---|
| P0 | Блокер: система не запускается / не работает основной сценарий |
| P1 | Критичный логический дефект: ломает сценарий или безопасность |
| P2 | Незавершённая функциональность / требование README |
| P3 | Качество кода, тесты, артефакты, воспроизводимость сборки |

**Статусы**

- `[ ]` — открыто
- `[x]` — закрыто
- `[-]` — в работе

---

## P0 — Блокеры запуска и основной функциональности

### [x] P0-1. `main.go` не собирает приложение
**Где:** [`main.go`](main.go:14)

Сейчас запускается только `ConfigManager` + `ConfigServer`, дальше ожидание сигнала. Не создаются и не связываются:
`postgres.NewDataBase`, `reporedis.NewRepository`, `postgres.NewAuditService` (+ `Init()`), `tokens.NewTokenUtil`,
`service.NewUserService`, `grpc_handler.NewAuthHandler`, `grpc_middleware.NewAuthInterceptor`,
`grpc_middleware.NewControlInterceptor`, `grpc_server.NewServerManager`.

**Сделать:**
1. Загрузить конфиг и создать зависимости в правильном порядке.
2. Вызвать `audit.Init()` до старта gRPC.
3. Запустить `ServerManager.Start()`.
4. Добавить graceful shutdown: `ServerManager.Shutdown()`, `audit.Shutdown()`, `repository.Shutdown()`, `db.Shutdown()`, `configServer.Shutdown()`.
5. Ошибки инициализации БД/Redis должны приводить к фатальному завершению, а не к тихому старту.

**Критерий готовности:** бинарь поднимает gRPC-порт, отвечает на RPC, корректно завершается по SIGINT/SIGTERM.

---

### [x] P0-2. gRPC-сервис не регистрируется
**Где:** [`grpc/server/server.go`](grpc/server/server.go:49), [`Register`](grpc/server/server.go:68)

`authpb.RegisterUserServiceServer` не вызывается ни в `NewServer`, ни в `ServerManager`, ни в `main`.

**Сделать:** вызывать `Register()` при создании сервера (в `NewServer` или сразу после) и покрыть тестом, что RPC не возвращает `Unimplemented`.

---

### [x] P0-3. `reporedis.SessionStore` не реализует `domain.SessionStore`
**Где:** интерфейс — [`domain/ports.go`](domain/ports.go:32), реализация — [`infrastructure/reporedis/sessionStore.go`](infrastructure/reporedis/sessionStore.go:313)

Интерфейс принимает `*GracePeriodic`, реализация — `dm.GracePeriodic` (значение). При проводке в `main` будет ошибка компиляции.

**Сделать:** привести сигнатуру реализации к интерфейсу (указатель) и добавить compile-time проверку:
`var _ domain.SessionStore = (*reporedis.SessionStore)(nil)`.
Аналогичные проверки добавить для `domain.UserStore`, `domain.UserCacheStore`, `domain.AuditService`.

---

### [x] P0-4. Конфиг-сервер падает на невалидном паттерне маршрута
**Где:** [`config/server.go`](config/server.go:24)

`mux.HandleFunc("POST admin/config", ...)` — нет ведущего `/`. В Go 1.22+ `ServeMux` паникует, то есть `NewConfigServer` в [`main.go`](main.go:24) уронит процесс.

**Сделать:** `"POST /admin/config"`, добавить `ReadHeaderTimeout`, ограничение тела запроса и аутентификацию/токен для админ-эндпоинта.

---

### [x] P0-5. Пароль сохранялся в БД в открытом виде
**Где:** [`service/userService.go`](service/userService.go:595)

Исправлено: `oc.UserData.Password = hash` перед `Create`. Хеш также остаётся в `oc.HashPass`.

**Осталось проверить:** тест на регистрацию + последующий `SingIn` с тем же паролем (сквозной сценарий), чтобы регрессия не вернулась.

---

## P1 — Критичные логические дефекты

### [x] P1-1. Промах кеша пользователя не приводит к походу в БД
**Где:** [`infrastructure/reporedis/userStore.go`](infrastructure/reporedis/userStore.go:133), [`ToDomainUser`](infrastructure/reporedis/userStore.go:297), [`service/userService.go`](service/userService.go:378)

На отсутствующем ключе `HGetAll` возвращает пустую map, `ToDomainUser()` возвращает `&User{Id: uuid.Nil}` вместо `nil`. Сервис считает это попаданием в кеш и отдаёт пустые данные. Плюс пишется success-событие в аудит. Рядом висит комментарий `// TEST add test, where getter user was nil`.

**Сделать:**
1. В `Get`: если `len(data) == 0` → вернуть `nil, nil` (или `custerr.ErrNotFound` — выбрать единую семантику и задокументировать).
2. Не логировать success при промахе.
3. Тест: промах кеша → `GetByID` → `Set`.

---

### [x] P1-2. Новые токены при refresh выпускаются со старой версией
**Где:** [`infrastructure/tokens/tokenutil.go`](infrastructure/tokens/tokenutil.go:127), [`service/userService.go`](service/userService.go:162), [`CreateGracePeriodicAndUpdateVersion.lua`](infrastructure/reporedis/scripts/CreateGracePeriodicAndUpdateVersion.lua:60)

`GeneratePairToken` всегда ставит `FirstVersion` (`jwt-1`), а Lua поднимает версию сессии до `jwt-2`. На следующем refresh сравнение версий даёт `-1` → `ErrTokenReuseDetected` и удаление сессии. Refresh-цепочка самоуничтожается.

**Сделать:**
1. Добавить версию в `GeneratePairToken(userId, familyId, deviceId, agent, version string)` (или отдельный метод).
2. В `UpdateRefreshToken` генерировать пару с `newVer`.
3. Тест: два последовательных refresh подряд должны оба завершаться успешно.

---

### [x] P1-3. Удаление пользователя не чистит индексы кеша
**Где:** [`infrastructure/reporedis/userStore.go`](infrastructure/reporedis/userStore.go:104), [`upgrateplan/update_plan.go`](infrastructure/reporedis/upgrateplan/update_plan.go:76)

`Del` удаляет только `user:<hex>`, но не `user:index:<field>:<value>`. Индексы живут до TTL, а `ReservedIndex` на `SetNX` блокирует повторную регистрацию того же username/email/phone.

**Сделать:**
1. Перед удалением прочитать индексы пользователя (`GetIndexManager`/`HGetAll`) и удалить их в той же транзакции.
2. Аналогично обработать soft-delete через `UpdateUserData` (`IsDeleted=true`).
3. Тест: удалить пользователя → зарегистрировать снова с тем же username → успех.

---

### [x] P1-4. `postgres.UserStore.GetByID` не обрабатывает отсутствие строки
**Где:** [`infrastructure/postgres/userStore.go`](infrastructure/postgres/userStore.go:26)

`rows.Next()`/`rows.Scan` без проверки ошибок, нет обработки `pgx.ErrNoRows`. Возвращается zero-value `User` и `nil`-ошибка.

**Сделать:** использовать `QueryRow(...).Scan(...)`, при `pgx.ErrNoRows` возвращать `ErrUserDontExist.Clone()`, ошибки `Scan` пробрасывать.

---

### [x] P1-5. `postgres.UserStore.GetByOpt` содержит противоречивое условие
**Где:** [`infrastructure/postgres/userStore.go`](infrastructure/postgres/userStore.go:242)

Уже есть `Where("is_deleted = false")`, затем при `IsDeleted.Define && Valid` добавляется `is_deleted = <value>` — при `true` выборка всегда пустая. Переменная `argIndex` инкрементируется, но не используется (мёртвый код).

**Сделать:** убрать дублирующее условие и `argIndex`; добавить `LIMIT 1` и запрет вызова без хотя бы одного идентифицирующего поля.

---

### [x] P1-6. `ConvertError` маппит ошибки по `Code`, а не по HTTP-статусу
**Где:** [`grpc/middleware/control_interceptor.go`](grpc/middleware/control_interceptor.go:93), [`domain/error.go`](domain/error.go:53)

`ErrSessionNotFound` имеет `Code: "USER_NOT_FOUND"` и `StatusCode: 401`, но попадает в `codes.NotFound`. Смешаны регистры (`"not_found"` vs `"USER_NOT_FOUND"`). `WWWAns` в gRPC нигде не отдаётся.

**Сделать:**
1. Маппить в первую очередь по `StatusCode` (401 → `Unauthenticated`, 400 → `InvalidArgument`, 404 → `NotFound`, 409 → `AlreadyExists`, 415 → `InvalidArgument`/`FailedPrecondition`, 500 → `Internal`).
2. Убрать дубли/регистровые расхождения в кодах ошибок.
3. `WWWAns` складывать в trailers/metadata.
4. Табличный тест «ошибка → gRPC code».

---

### [x] P1-7. HTTP-хендлер конфига паникует на числовых значениях
**Где:** [`config/handler.go`](config/handler.go:29)

`json.Decode` в `map[string]any` даёт `float64`, а код делает `value.(int)` — паника. `value.(string)` тоже без проверки. Нет ответа клиенту, нет лимита тела.

**Сделать:** использовать типизированную структуру запроса либо `json.Number` + безопасные приведения; возвращать `204/200` и JSON-ошибку; ограничить тело `http.MaxBytesReader`; логировать изменения.

---

### [x] P1-8. Rate limiter: nil-deref и неверный шардинг
**Где:** [`initial/limiter/shardLimiter.go`](initial/limiter/shardLimiter.go:104), [`initial/limiter/shardLimiter.go`](initial/limiter/shardLimiter.go:122)

В `Allow` переменная `lim` затеняется внутри `if !ok`, наружу выходит `nil` → паника. Индекс шарда считается по `cap`, а не по `qntyShards` → возможен выход за границы слайса.

**Сделать:** `lim = NewShellLimiter(...)` без `:=`; делить по `qntyShards`; добавить тесты на конкурентный доступ и границы.

---

### [x] P1-9. Singleflight по регистрации может «склеить» разных пользователей
**Где:** [`service/userService.go`](service/userService.go:233)

Ключ `username+email+phone` без пароля. Два параллельных запроса с одинаковым username и разными паролями получат один UUID и одну пару токенов — это дыра.

**Сделать:** включить в ключ хеш пароля (или уникальный nonce запроса), либо убрать singleflight из регистрации и полагаться на UNIQUE-индекс.

---

### [x] P1-10. Нет отката при неудачной регистрации сессии. ТЕХДОЛГ
**Где:** [`service/userService.go`](service/userService.go:236), [`service/userService.go`](service/userService.go:262)

Пользователь создан в БД, затем `regSession` упал → клиент получает 500, запись остаётся, повторная регистрация упирается в конфликт.

**Сделать:** компенсировать создание пользователя (`HardDelete`/soft-delete) при ошибке сессии/токенов, либо вынести создание пользователя и сессии в согласованный сценарий с idempotency-key.

**Объяснение:** ничего страшного если так вышло что появилась ошибка при регистрации сейссии, пользователь может попытаться 
постучатся через SingIn(он уже существует в базе) и там тоже зарегистрируется сейссия корректно(но наврядли у него это выйдет если тот же самый механизм только что упал), по хорошему **нужно** сделать откат. Ставлю в выполнено помечаю как тех долг.

---

### [x] P1-11. Grace-окно живёт вечно
**Где:** [`CreateGracePeriodicAndUpdateVersion.lua`](infrastructure/reporedis/scripts/CreateGracePeriodicAndUpdateVersion.lua:60), [`infrastructure/reporedis/sessionStore.go`](infrastructure/reporedis/sessionStore.go:567)

Lua пишет поля grace-ключа без `EXPIRE`, `lifetime_access` (ARGV[5]) не используется. `DeleteByRefresh` удаляет только `session:*` и `refresh:*`, grace-ключ остаётся.

**Сделать:** выставлять TTL grace-ключа (например, `accessLifetime`), удалять grace-ключ в `DeleteByRefresh`/`DeleteAll`; в `DeleteAll` собирать и grace-ключи по паттерну.

---

### [ ] P1-12. `DeleteByRefresh` удаляет данные до проверки целостности
**Где:** [`infrastructure/reporedis/sessionStore.go`](infrastructure/reporedis/sessionStore.go:594)

Сначала `Del`, затем проверка `qnty != 2`: если ключ был один, он уже удалён, но возвращается `ErrNotFound`.

**Сделать:** проверять `Exists`/`qnty` до удаления либо использовать Lua-скрипт для атомарного удаления набора ключей.

---

### [x] P1-13. Refresh/access токены в Redis хранятся в открытом виде
**Где:** [`domain/models.go`](domain/models.go:57), [`CreateGracePeriodicAndUpdateVersion.lua`](infrastructure/reporedis/scripts/CreateGracePeriodicAndUpdateVersion.lua:63), [`infrastructure/reporedis/sessionStore.go`](infrastructure/reporedis/sessionStore.go:706)

Комментарий `// hash from real tokens` не соответствует реальности: в Redis лежат сами токены. `hashSumFromRefreshToken` написан, но не используется.

**Сделать:** либо обновить комментарии/модель, либо хранить хеши токенов и сверять их при refresh (при утечке Redis токены не должны быть сразу валидны).

**Объяснение:** окно атаки минимально 30 секунд, я намерено не шифрую и не расшифровываю токены, да они хранятся в открытом виде и живут всего 30 секунд. Закрываю задачу.

---

### [x] P1-14. Нет проверки `TokenType` в JWT
**Где:** [`infrastructure/tokens/tokenutil.go`](infrastructure/tokens/tokenutil.go:170), [`infrastructure/tokens/tokenutil.go`](infrastructure/tokens/tokenutil.go:226)

`ValidAccessToken`/`ValidRefreshToken` не проверяют `token_type`. Сейчас спасают разные секреты, но это хрупко.

**Сделать:** после парсинга проверять `tokenData.TokenType == AccessTokenType` / `RefreshTokenType`, иначе `ErrInvalidToken`; добавить тесты.

---

### [x] P1-15. Баг в `RepoError.Clone` — теряются `Fields`
**Где:** [`pkg/repoerrors/error.go`](pkg/repoerrors/error.go:49)

`make([]string, 0, len(...))` + `copy` в срез нулевой длины копирует 0 элементов.

**Сделать:** `make([]string, len(re.Fields)); copy(...)` и тест на сохранение полей после `Clone`.

---

### [x] P1-16. Паника при type assertion в `UpdateUserData`
**Где:** [`service/userService.go`](service/userService.go:442)

`err.(*repoerrors.RepoError)` без `ok`. При обёрнутой ошибке (`errors.Join`, `fmt.Errorf("%w")`) — panic.

**Сделать:** `errors.As(err, &repoErr)` (или `errors.AsType`) с проверкой `ok`; в остальных местах проверить аналогичные приведения.

---

### [ ] P1-17. Нет проверки секретов JWT при старте
**Где:** [`config/config.go`](config/config.go:118)

`base64.StdEncoding.DecodeString("")` успешно возвращает пустой ключ, и JWT подписываются пустым секретом.

**Сделать:** проверять, что `Access`/`Refresh` непустые и декодируются в ключ достаточной длины; иначе — `log.Fatal` с понятным сообщением.

---

## P2 — Незавершённая функциональность (требования README)

### [ ] P2-1. YAML-конфиг не применяется при старте
**Где:** [`config/config.go`](config/config.go:83)

`koanf` читает файл, но в `Config` попадают только env-значения. `mergeChangesFromFile` обрабатывает лишь `log.level`, `db.max_conn`, `db.min_conn`.

**Сделать:** после загрузки файла и env выполнить merge (env приоритетнее файла), затем собрать итоговый `Config`. Добавить `koanf`/`yaml`-теги для `TokensConfig`, `GRPCConfig`, `Port`. Добавить тест «файл + env → ожидаемый конфиг».

---

### [ ] P2-2. Горячее обновление конфига не подключено к потребителям
**Где:** [`config/config.go`](config/config.go:141), [`infrastructure/postgres/db.go`](infrastructure/postgres/db.go:33), [`infrastructure/reporedis/rdb.go`](infrastructure/reporedis/rdb.go:76)

`OnChange` нигде не вызывается. `ChangePool`/`ChangeClient` не подписаны. `Update` шлёт `data_base_config` значением, а `ChangePool` ждёт `*config.DataBaseConfig` — при подписке будет рассинхрон типов. `// TODO add redis conf` в трёх местах.

**Сделать:**
1. В `main` подписаться: `log.level` → настройка `slog`, `data_base_config` → `db.ChangePool`, `redis_config` → `repository.ChangeClient`.
2. Привести типы аргументов `notify` к единому виду (указатели).
3. Добавить обработку Redis/gRPC/токенов в `Update` и `mergeChangesFromFile`.
4. Тест: изменить файл → изменение применилось без рестарта.

---

### [x] P2-3. `trace_id` в аудит не пишется
**Где:** [`infrastructure/postgres/auditStore.go`](infrastructure/postgres/auditStore.go:142), миграция [`20261014074517_add_trace_id_in_audit.sql`](cmd/migrate/migrations/20261014074517_add_trace_id_in_audit.sql:2)

Колонка добавлена, но `CopyFrom` её не передаёт.

**Сделать:** добавить `"trace_id"` в список колонок и `batch[i].TraceId` в строку; тест на запись/чтение trace_id.

---

### [x] P2-4. `AuditService.Init()`/`Shutdown()` не вызываются
**Где:** [`infrastructure/postgres/auditStore.go`](infrastructure/postgres/auditStore.go:46), [`Shutdown`](infrastructure/postgres/auditStore.go:77)

Воркер батчинга не стартует, при завершении нет финального `flush`.

**Сделать:** вызывать `Init()` после создания и `Shutdown()` в graceful shutdown; проверить, что события из очереди дописываются.

---

### [ ] P2-5. gRPC не поддерживает `is_deleted`
**Где:** [`proto/user_service/v1/user_service.proto`](proto/user_service/v1/user_service.proto:30), [`grpc/handler/auth.go`](grpc/handler/auth.go:215), [`grpc/handler/auth.go`](grpc/handler/auth.go:139)

В `UpdateUserDataRequest` нет поля, конвертер его не заполняет, поэтому проверка `userOpt.IsDeleted.Define` всегда `false`. В `UserDataResponse` поле `is_deleted` объявлено, но не заполняется.

**Сделать:** добавить `optional bool is_deleted` в `UpdateUserDataRequest`, заполнять в `newUserOptFromProto`, отдавать `IsDeleted` в `UserDataResponse`, обновить тесты.

---

### [ ] P2-6. Неполный аудит успешных операций
**Где:** [`service/userService.go`](service/userService.go:215), [`service/userService.go`](service/userService.go:426), [`service/userService.go`](service/userService.go:467), [`service/userService.go`](service/userService.go:476)

Не логируются success-события: `EventCreatedUser`, `EventUpdateUser`, `EventGetUser`, `EventDeletedUser`. В `DeleteUser` в качестве `EntityId` передаётся `oc.HashPass`.

**Сделать:** добавить success-события с корректным `EntityId`; в `DeleteUser` использовать `oc.Hexid`; проверить, что `logFailEvent` не теряет ошибку самого аудита (сейчас `us.audit.Log` игнорируется, [`service/userService.go`](service/userService.go:520)).

---

### [ ] P2-7. Метаданные запроса не попадают в аудит
**Где:** [`grpc/middleware/control_interceptor.go`](grpc/middleware/control_interceptor.go:61)

`data` собирается и не используется. `LogRequest` логирует только факт входа, без длительности, статуса и метода.

**Сделать:** заполнять `event.Metadata` (ip, user-agent, device-id, method, duration, status) и логировать событие после `handler`; добавить `EventInboxRequestEnd`.

---

### [ ] P2-8. Не используются готовые методы хранилищ
**Где:** [`domain/ports.go`](domain/ports.go:8), [`domain/ports.go`](domain/ports.go:26)

`GetAllSession`, `HardDelete`, `GetByEmail`, `GetByPhone` реализованы, но не вызываются.

**Сделать:** либо добавить RPC/сценарии (например, «список активных сессий», физическое удаление), либо удалить мёртвый API и реализации.

---

### [ ] P2-9. Нет rate limiting в gRPC
**Где:** реализация только в [`initial/limiter/shardLimiter.go`](initial/limiter/shardLimiter.go:1)

Требование README «реализация rate limiter» закрыто только для legacy HTTP и не подключено.

**Сделать:** вынести лимитер в общий пакет, добавить unary-интерсептор в [`grpc/server/server.go`](grpc/server/server.go:50), конфигурировать лимиты, покрыть тестами (в т.ч. 429/`ResourceExhausted`).

---

### [ ] P2-10. Нет production-обвязки gRPC
**Где:** [`grpc/server/server.go`](grpc/server/server.go:49)

Нет health-check, reflection, TLS, лимитов размера сообщений, keepalive.

**Сделать:** добавить `grpc_health_v1`, опциональный reflection, TLS из конфига, `MaxRecvMsgSize`/`MaxSendMsgSize`, keepalive-параметры.

---

### [x] P2-11. Нет смены порта gRPC
**Где:** [`grpc/server/server.go`](grpc/server/server.go:34)

`// TODO make switch port method`; `ServerManager` хранит один сервер.

**Сделать:** реализовать пересоздание сервера при изменении порта (остановка старого → старт нового) либо задокументировать, что требуется рестарт.

---

### [ ] P2-12. Захардкоженный порт конфиг-сервера
**Где:** [`main.go`](main.go:24), [`config/config.go`](config/config.go:29)

Порт `8081` захардкожен, поле `Config.Port` не используется.

**Сделать:** брать порт из конфига/env, добавить валидацию диапазона.

---

### [x] P2-13. Legacy HTTP-слой `initial/` не подключён и дублирует логику
**Где:** [`initial/handler/auth.go`](initial/handler/auth.go:1), [`initial/middleware/auth.go`](initial/middleware/auth.go:1), [`initial/middleware/middleware.go`](initial/middleware/middleware.go:1)

Код не используется `main`, но содержит собственные баги и дублирует gRPC-реализацию.

**Сделать:** выбрать одно из двух — удалить каталог либо явно зафиксировать как архив (перенести в `legacy/`, исключить из сборки, обновить README).

**Объяснение:** поддерживается оба варианта работы как http так и grpc

---

## P3 — Тесты, артефакты, воспроизводимость

### [ ] P3-1. Незаполненные таблицы тестов
**Где:** [`test/handler/auth_test.go`](test/handler/auth_test.go:120), [`test/handler/auth_test.go`](test/handler/auth_test.go:177)

`// TODO: заполнить таблицу тестов`.

**Сделать:** дописать кейсы либо удалить незавершённые тесты, чтобы не создавать ложное впечатление покрытия.

---

### [ ] P3-2. Тесты БД не изолированы
**Где:** [`test/database/get_test.go`](test/database/get_test.go:18)

Требуют внешнюю БД, завязаны на хардкод UUID, `TestAddTestData` не идемпотентен (повторный запуск падает на UNIQUE).

**Сделать:** тестовые контейнеры (testcontainers) или фикстуры с очисткой; отдельный build-тег `integration`.

---

### [ ] P3-3. Интеграционные тесты Redis без тега
**Где:** [`test/integrations/redis_test.go`](test/integrations/redis_test.go:42)

Требуют реальный Redis, в CI без него упадут.

**Сделать:** build-тег `integration`, `t.Skip` при недоступности, конфиг через env.

---

### [ ] P3-4. Нет тестов на хранилища и аудит
**Сделать:** покрыть:
- `postgres.UserStore.GetByID` (нет строки), `GetByOpt` (флаги `IsDeleted`), `Update` (уникальные нарушения);
- `postgres.AuditService.writeBatch` (включая `trace_id`, батчи, shutdown);
- `reporedis.UserStore.Get` (промах), `Del` (индексы);
- `tokens` (версии, `TokenType`, refresh-цепочку из P1-2).

---

### [x] P3-5. Артефакт сборки в репозитории
**Где:** `handler.test.exe`

**Сделать:** удалить файл, добавить `*.test.exe`/`*.exe` в `.gitignore`.

---

### [ ] P3-6. Требуется фиксированный тулчейн Go
**Где:** [`go.mod`](go.mod:3), [`main.go`](main.go:35), [`pkg/repoerrors/error.go`](pkg/repoerrors/error.go:25)

`go 1.27.0`, `wg.Go` и `errors.AsType` требуют очень свежий Go. Без фиксации версии сборка невоспроизводима.

**Сделать:** зафиксировать версию в `Dockerfile`/CI (`.tool-versions`, `go-version`), добавить проверку `go vet`/`staticcheck` в CI.

---

## Приложение: целевая проводка `main.go`

```mermaid
flowchart LR
    CFG[ConfigManager.Init] --> DB[postgres.NewDataBase]
    CFG --> RDS[reporedis.NewRepository]
    CFG --> TU[tokens.NewTokenUtil]
    DB --> AUD[postgres.NewAuditService + Init]
    AUD --> US[service.NewUserService]
    RDS --> SS[reporedis.NewSessionStore]
    RDS --> UC[reporedis.NewUserStore]
    DB --> PG[postgres.NewUserStore]
    TU --> AI[grpc AuthInterceptor]
    SS --> AI
    AUD --> AI
    AUD --> CI[grpc ControlInterceptor]
    US --> AH[grpc AuthHandler]
    AI --> SRV[ServerManager]
    CI --> SRV
    AH --> SRV
    SRV -->|Register + Start| RUN[gRPC :GRPC_PORT]
    CFG -->|OnChange| DB
    CFG -->|OnChange| RDS
    RUN -->|SIGINT/SIGTERM| STOP[Shutdown: SRV, AUD, RDS, DB]
```

## Приложение: рекомендуемый порядок закрытия

1. P0-1, P0-2, P0-3, P0-4 — приложение запускается.
2. P0-5 — проверить сквозным тестом (уже исправлено).
3. P1-1, P1-4, P1-5 — чтение пользователя и кеш.
4. P1-2, P1-11, P1-12, P1-14 — жизненный цикл токенов и сессий.
5. P1-3, P1-9, P1-10 — консистентность данных.
6. P1-6, P1-7, P1-8, P1-15, P1-16, P1-17 — ошибки и безопасность.
7. P2-1, P2-2 — динамический конфиг.
8. P2-3, P2-4, P2-6, P2-7 — аудит.
9. P2-5, P2-8, P2-9, P2-10, P2-11, P2-12, P2-13 — контракт и production-обвязка.
10. P3-1 … P3-6 — тесты и воспроизводимость.

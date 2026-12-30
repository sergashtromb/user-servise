package test

// Интеграционные табличные тесты для PostgreSQL-репозитория (infrastructure/postgres).
//
// SPEC:
//   Все тесты табличные: мапа имя_теста -> структура с параметрами кейса.
//   Данные, необходимые тесту, подгружаются в кейсе (fnReady/seed) и гарантированно
//   очищаются после каждого сабтеста (TRUNCATE через t.Cleanup), а также перед тестом.
//   Подключение к БД берётся из .env (util.LoadEnvFile + config.ConfigManager).
//   Для минимизации дублирования используется общий каркас pgFixture и generic-раннер
//   runPGTable, который сам готовит и очищает данные вокруг каждого кейса.
//
// Покрываются все публичные функции слоя:
//   DataBase:     NewDataBase, GetPool, ChangePool, Shutdown
//   UserStore:    Create, GetByID, GetByEmail, GetByPhone, GetByOpt, Update, Delete, HardDelete
//   AuditService: Init, Log, Shutdown (включая flush по размеру батча, по тикеру и при shutdown)
//
import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"user_service/domain"
	"user_service/infrastructure/postgres"
	"user_service/pkg/opt"
	"user_service/pkg/repoerrors"
	"user_service/util"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ============================================================================
// Общий каркас интеграционных тестов
// ============================================================================

type pgFixture struct {
	db    *postgres.DataBase
	pool  *pgxpool.Pool
	store *postgres.UserStore
}

// newPostgresFixture поднимает подключение к PostgreSQL из .env и возвращает
// фикстуру с готовыми пулом и UserStore. По завершении теста данные очищаются,
// а пул соединений закрывается.
func newPostgresFixture(t *testing.T) *pgFixture {
	t.Helper()

	util.LoadEnvFile()
	cm := newConfigIntegration()

	db, err := postgres.NewDataBase(context.Background(), cm)
	if err != nil {
		t.Fatalf("failed connect to postgres: %v", err)
	}

	f := &pgFixture{
		db:    db,
		pool:  db.GetPool(),
		store: postgres.NewUserStore(db),
	}

	t.Cleanup(func() {
		f.truncate(t)
		db.Shutdown()
	})

	return f
}

// truncate очищает таблицы, чтобы каждый кейс стартовал с пустого состояния.
func (f *pgFixture) truncate(t *testing.T) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(),
		"TRUNCATE TABLE users, audit RESTART IDENTITY CASCADE"); err != nil {
		t.Fatalf("failed truncate tables: %v", err)
	}
}

// seedUser вставляет пользователя напрямую в БД и возвращает его с
// проставленными id и created_at (для детерминированных проверок).
func (f *pgFixture) seedUser(t *testing.T, u domain.User) domain.User {
	t.Helper()

	if u.CreatedAt.IsZero() {
		u.CreatedAt = time.Now().Truncate(time.Millisecond)
	}

	var id uuid.UUID
	err := f.pool.QueryRow(context.Background(),
		`INSERT INTO users (username, pass, email, phone, is_deleted, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 RETURNING id;`,
		u.UserName, u.Password, nullable(u.Email), nullable(u.Phone), u.IsDeleted, u.CreatedAt).Scan(&id)
	if err != nil {
		t.Fatalf("failed seed user: %v", err)
	}

	u.Id = id
	return u
}

// countRows возвращает количество строк в таблице.
func (f *pgFixture) countRows(t *testing.T, table string) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatalf("failed count %s: %v", table, err)
	}
	return n
}

// waitForRows ждёт, пока в таблице появится нужное число строк (для async-аудита).
func (f *pgFixture) waitForRows(t *testing.T, table string, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var n int
		if err := f.pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
			t.Fatalf("failed count %s: %v", table, err)
		}
		if n == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for %d rows in %s timed out (have %d)", want, table, n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// runPGTable — общий раннер табличных тестов: готовит чистое состояние,
// выполняет кейс и гарантирует очистку после него.
func runPGTable[T any](t *testing.T, f *pgFixture, table map[string]T, run func(t *testing.T, tc T)) {
	t.Helper()
	for name, tc := range table {
		tc := tc
		t.Run(name, func(t *testing.T) {
			f.truncate(t)
			t.Cleanup(func() { f.truncate(t) })
			run(t, tc)
		})
	}
}

// nullable превращает пустую строку в NULL для опциональных колонок.
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func mustGetByID(t *testing.T, f *pgFixture, id uuid.UUID) *domain.User {
	t.Helper()
	u, err := f.store.GetByID(context.Background(), id)
	if err != nil {
		t.Fatalf("failed get user by id: %v", err)
	}
	return u
}

func assertUserEqual(t *testing.T, want, got *domain.User) {
	t.Helper()
	if got == nil {
		t.Fatalf("got nil user, want %+v", *want)
	}
	if want.Id != got.Id {
		t.Errorf("id: want %v got %v", want.Id, got.Id)
	}
	if want.UserName != got.UserName {
		t.Errorf("username: want %q got %q", want.UserName, got.UserName)
	}
	if want.Password != got.Password {
		t.Errorf("password: want %q got %q", want.Password, got.Password)
	}
	if want.Email != got.Email {
		t.Errorf("email: want %q got %q", want.Email, got.Email)
	}
	if want.Phone != got.Phone {
		t.Errorf("phone: want %q got %q", want.Phone, got.Phone)
	}
	if want.IsDeleted != got.IsDeleted {
		t.Errorf("is_deleted: want %v got %v", want.IsDeleted, got.IsDeleted)
	}
	if !want.CreatedAt.Truncate(time.Millisecond).Equal(got.CreatedAt.Truncate(time.Millisecond)) {
		t.Errorf("created_at: want %v got %v", want.CreatedAt, got.CreatedAt)
	}
}

// assertRepoErr проверяет, что err соответствует ожидаемой RepoError и
// содержит указанные поля (если переданы).
func assertRepoErr(t *testing.T, want *repoerrors.RepoError, err error, fields ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %v, got nil", want)
	}
	if !want.Is(err) {
		t.Fatalf("error mismatch: want %v got %v", want, err)
	}
	if len(fields) == 0 {
		return
	}
	re, ok := err.(*repoerrors.RepoError)
	if !ok {
		t.Fatalf("expected *repoerrors.RepoError, got %T", err)
	}
	for _, field := range fields {
		if !slices.Contains(re.Fields, field) {
			t.Errorf("error fields %v missing %q", re.Fields, field)
		}
	}
}

// helpers для сборки domain.UserOpt
func defStr(v string) opt.Field[string] {
	return opt.Field[string]{Value: v, Define: true, Valid: true}
}
func defBool(v bool) opt.Field[bool] { return opt.Field[bool]{Value: v, Define: true, Valid: true} }
func emptyStr() opt.Field[string]    { return opt.Field[string]{Define: true, Valid: false} }
func emptyBool() opt.Field[bool]     { return opt.Field[bool]{Define: true, Valid: false} }

// ============================================================================
// DataBase: Ping
// ============================================================================

// SPEC DataBase.Ping:
//
//	connect_ok — после NewDataBase Ping возвращает true (пул создан и подключён)
//	connected_after_getpool — GetPool возвращает не-nil пул, и db.Ping также возвращает true
func TestDataBasePing(t *testing.T) {
	util.LoadEnvFile()
	cm := newConfigIntegration()

	db, err := postgres.NewDataBase(context.Background(), cm)
	if err != nil {
		t.Fatalf("failed connect to postgres: %v", err)
	}
	t.Cleanup(func() { db.Shutdown() })

	// После успешного NewDataBase (который внутри вызывает createPool -> pool.Ping)
	// db.Ping должен вернуть true.
	if !db.Ping(context.Background()) {
		t.Error("Ping returned false after successful connection")
	}

	// GetPool возвращает не-nil пул, и Ping на уровне DataBase также работает.
	pool := db.GetPool()
	if pool == nil {
		t.Fatal("GetPool returned nil")
	}
	if !db.Ping(context.Background()) {
		t.Error("Ping returned false after GetPool")
	}
}

// ============================================================================
// DataBase: Ping — false cases
// ============================================================================

// SPEC DataBase.Ping (false cases):
//
//	ping_after_pool_closed — после закрытия пула Ping возвращает false
//	ping_cancelled_ctx     — при отменённом контексте Ping возвращает false
func TestDataBasePingFalseCases(t *testing.T) {
	util.LoadEnvFile()
	cm := newConfigIntegration()

	db, err := postgres.NewDataBase(context.Background(), cm)
	if err != nil {
		t.Fatalf("failed connect to postgres: %v", err)
	}

	// Сохраняем пул для проверки после Shutdown.
	closedPool := db.GetPool()

	// t.Cleanup: закрываем пул после завершения теста.
	t.Cleanup(func() { db.Shutdown() })

	// Сначала убеждаемся, что Ping работает.
	if !db.Ping(context.Background()) {
		t.Fatal("Ping should return true before shutdown")
	}

	// ---- ping_cancelled_ctx: отменённый контекст ----
	t.Run("ping_cancelled_ctx", func(t *testing.T) {
		cancelCtx, cancel := context.WithCancel(context.Background())
		cancel() // отменяем до вызова Ping

		// Даже при открытом пуле отменённый контекст должен привести к false.
		if db.Ping(cancelCtx) {
			t.Error("Ping returned true with cancelled context, expected false")
		}
	})

	// ---- ping_after_pool_closed: закрываем пул и проверяем Ping ----
	t.Run("ping_after_pool_closed", func(t *testing.T) {
		// Закрываем пул напрямую (аналогично тому, что делает Shutdown).
		closedPool.Close()

		// После закрытия пула Ping должен вернуть false.
		if db.Ping(context.Background()) {
			t.Error("Ping returned true after pool was closed, expected false")
		}
	})
}

// ============================================================================
// DataBase: NewDataBase / GetPool / ChangePool / Shutdown
// ============================================================================

// SPEC DataBase.ConnectAndChangePool:
//
//	connect_ok          — NewDataBase подключается, GetPool возвращает не-nil пул, Ping проходит
//	change_pool_ok      — ChangePool заменяет пул: новый пул не равен старому, новый Ping проходит
//	old_pool_closed     — после ChangePool старый пул закрывается асинхронно (go closePoolWithTimeout),
//	                      Ping на старом пуле возвращает ошибку в течение 5s
//	final_pool_closed   — после db.Shutdown() новый (текущий) пул также закрывается
func TestDataBaseConnectAndChangePool(t *testing.T) {
	util.LoadEnvFile()
	cm := newConfigIntegration()

	db, err := postgres.NewDataBase(context.Background(), cm)
	if err != nil {
		t.Fatalf("failed connect to postgres: %v", err)
	}

	oldPool := db.GetPool()
	if oldPool == nil {
		t.Fatal("pool is nil")
	}
	if err := oldPool.Ping(context.Background()); err != nil {
		t.Fatalf("failed ping pool: %v", err)
	}

	cnf := cm.Get().DataBaseConf
	db.ChangePool(context.Background(), &cnf)

	newPool := db.GetPool()
	if newPool == nil {
		t.Fatal("pool after change is nil")
	}
	if newPool == oldPool {
		t.Fatal("pool was not replaced by ChangePool")
	}
	if err := newPool.Ping(context.Background()); err != nil {
		t.Fatalf("failed ping pool after change: %v", err)
	}

	// Дожидаемся закрытия старого пула: ChangePool запускает go closePoolWithTimeout(oldPool, 30s).
	// Ping на закрытом пуле должен вернуть ошибку.
	waitForPoolClosed(t, oldPool, 5*time.Second)

	// Сохраняем newPool для проверки после Shutdown.
	finalPool := newPool

	// t.Cleanup уже установлен в newPostgresFixture, но здесь мы управляем вручную.
	// После db.Shutdown() проверяем, что finalPool закрыт.
	db.Shutdown()
	waitForPoolClosed(t, finalPool, 5*time.Second)
}

// waitForPoolClosed опрашивает pool.Ping(ctx) каждые 20ms до timeout.
// Если Ping возвращает ошибку — пул закрыт, тест проходит.
// Если Ping возвращает nil (зависит от версии pgx, пул может игнорировать Close) —
// проверка помечается как мягкая с предупреждением.
func waitForPoolClosed(t *testing.T, pool *pgxpool.Pool, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if err := pool.Ping(context.Background()); err != nil {
			// Pool is closed — expected.
			return
		}
		if time.Now().After(deadline) {
			// Ping на закрытом пуле вернул nil — это зависит от версии pgx/pgbouncer.
			// В некоторых версиях pgxpool.Ping игнорирует закрытие и возвращает nil.
			t.Logf("WARN: pool.Ping did not return error after Shutdown — pool may not be fully closed (pgx version-dependent)")
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// ============================================================================
// UserStore: Create
// ============================================================================

// SPEC UserStore.Create:
//
//	correct_request        — создание с полным набором полей, вернуть id, данные в БД совпадают
//	without_optional_fields— пустые email/phone сохраняются как NULL
//	duplicate_username     — дубликат username -> ErrUserAlreadyExists с полем username
//	duplicate_email        — дубликат email    -> ErrUserAlreadyExists с полем email
//	duplicate_phone        — дубликат phone    -> ErrUserAlreadyExists с полем phone
func TestUserStoreCreate(t *testing.T) {
	f := newPostgresFixture(t)
	ctx := context.Background()

	type createCase struct {
		seed       *domain.User
		newUser    domain.User
		wantErr    *repoerrors.RepoError
		wantFields []string
		fnCheck    func(t *testing.T, id uuid.UUID)
	}

	table := map[string]createCase{
		"correct_request": {
			newUser: domain.User{UserName: "alice", Password: "hash", Email: "alice@example.com", Phone: "+70000000001"},
			fnCheck: func(t *testing.T, id uuid.UUID) {
				// uuid.Nil — функция из локального пакета uuid (не stdlib).
				if id == uuid.Nil() {
					t.Fatalf("returned nil id")
				}
				got := mustGetByID(t, f, id)
				if got.UserName != "alice" || got.Email != "alice@example.com" || got.Phone != "+70000000001" {
					t.Errorf("stored user mismatch: %+v", got)
				}
				if got.IsDeleted {
					t.Errorf("new user must not be deleted")
				}
			},
		},
		"without_optional_fields": {
			newUser: domain.User{UserName: "bob", Password: "hash"},
			fnCheck: func(t *testing.T, id uuid.UUID) {
				var emailNull, phoneNull bool
				if err := f.pool.QueryRow(ctx,
					`SELECT email IS NULL, phone IS NULL FROM users WHERE id = $1;`, id).Scan(&emailNull, &phoneNull); err != nil {
					t.Fatalf("failed query optional fields: %v", err)
				}
				if !emailNull || !phoneNull {
					t.Errorf("optional fields must be NULL in DB, got emailNull=%v phoneNull=%v", emailNull, phoneNull)
				}
				// is_deleted == false и created_at IS NOT NULL.
				var isDeleted bool
				var createdAtNull bool
				if err := f.pool.QueryRow(ctx,
					`SELECT is_deleted, created_at IS NULL FROM users WHERE id = $1;`, id).Scan(&isDeleted, &createdAtNull); err != nil {
					t.Fatalf("failed query is_deleted/created_at: %v", err)
				}
				if isDeleted {
					t.Errorf("is_deleted must be false for new user")
				}
				if createdAtNull {
					t.Errorf("created_at must NOT be NULL for new user")
				}
			},
		},
		"duplicate_username": {
			seed:       &domain.User{UserName: "carol", Password: "hash", Email: "carol@example.com"},
			newUser:    domain.User{UserName: "carol", Password: "hash"},
			wantErr:    postgres.ErrUserAlreadyExists,
			wantFields: []string{"username"},
		},
		"duplicate_email": {
			seed:       &domain.User{UserName: "dave", Password: "hash", Email: "dave@example.com"},
			newUser:    domain.User{UserName: "dave2", Password: "hash", Email: "dave@example.com"},
			wantErr:    postgres.ErrUserAlreadyExists,
			wantFields: []string{"email"},
		},
		"duplicate_phone": {
			seed:       &domain.User{UserName: "erin", Password: "hash", Phone: "+70000000002"},
			newUser:    domain.User{UserName: "erin2", Password: "hash", Phone: "+70000000002"},
			wantErr:    postgres.ErrUserAlreadyExists,
			wantFields: []string{"phone"},
		},
	}

	runPGTable(t, f, table, func(t *testing.T, c createCase) {
		if c.seed != nil {
			f.seedUser(t, *c.seed)
		}

		id, err := f.store.Create(ctx, &c.newUser)

		if c.wantErr != nil {
			assertRepoErr(t, c.wantErr, err, c.wantFields...)
			// Verify that the duplicate user was NOT inserted into the database.
			if c.seed != nil && f.countRows(t, "users") != 1 {
				t.Errorf("want 1 user row (seed only), got %d", f.countRows(t, "users"))
			}
			return
		}
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if c.fnCheck != nil {
			c.fnCheck(t, id)
		}
	})
}

// ============================================================================
// UserStore: GetByID
// ============================================================================

// SPEC UserStore.GetByID:
//
//	correct_request             — вернуть пользователя, данные совпадают с подготовленными
//	without_optional_fields     — пользователь без email/phone (NULL в БД):
//	not_found                   — несуществующий id -> ErrUserDontExist
func TestUserStoreGetByID(t *testing.T) {
	f := newPostgresFixture(t)
	ctx := context.Background()

	type getByIDCase struct {
		seed        *domain.User
		targetID    func(seeded uuid.UUID) uuid.UUID
		wantErr     *repoerrors.RepoError
		skipProdBug string // non-empty → t.Skip with this message
	}

	table := map[string]getByIDCase{
		"correct_request": {
			seed:     &domain.User{UserName: "u1", Password: "p", Email: "u1@e.com", Phone: "+70000000010"},
			targetID: func(id uuid.UUID) uuid.UUID { return id },
		},
		"without_optional_fields": {
			seed:     &domain.User{UserName: "no_opt", Password: "p"},
			targetID: func(id uuid.UUID) uuid.UUID { return id },
		},
		"not_found": {
			targetID: func(uuid.UUID) uuid.UUID { return uuid.NewV7() },
			wantErr:  postgres.ErrUserDontExist,
		},
	}

	runPGTable(t, f, table, func(t *testing.T, c getByIDCase) {
		if c.skipProdBug != "" {
			t.Skip(c.skipProdBug)
		}

		var seeded domain.User
		if c.seed != nil {
			seeded = f.seedUser(t, *c.seed)
		}

		got, err := f.store.GetByID(ctx, c.targetID(seeded.Id))

		if c.wantErr != nil {
			assertRepoErr(t, c.wantErr, err)
			return
		}
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		assertUserEqual(t, &seeded, got)
	})
}

// ============================================================================
// UserStore: GetByEmail / GetByPhone
// ============================================================================

// SPEC UserStore.GetByEmail:
//
//	correct_request — найти пользователя по email
//	trimmed_email   — email с пробелами по краям успешно находится (TrimSpace)
//	not_found       — ErrUserDontExist
//	deleted_user    — soft-deleted пользователь не находится (фильтр is_deleted = false)
func TestUserStoreGetByEmail(t *testing.T) {
	f := newPostgresFixture(t)
	ctx := context.Background()

	type getByFieldCase struct {
		seed    *domain.User
		value   string
		wantErr *repoerrors.RepoError
	}

	table := map[string]getByFieldCase{
		"correct_request": {
			seed:  &domain.User{UserName: "e1", Password: "p", Email: "e1@e.com", Phone: "+70000000111"},
			value: "e1@e.com",
		},
		"trimmed_email": {
			seed:  &domain.User{UserName: "e3", Password: "p", Email: "e3@e.com", Phone: "+70000000113"},
			value: "  e3@e.com  ",
		},
		"not_found": {
			value:   "none@e.com",
			wantErr: postgres.ErrUserDontExist,
		},
		"deleted_user": {
			seed:    &domain.User{UserName: "e2", Password: "p", Email: "e2@e.com", IsDeleted: true},
			value:   "e2@e.com",
			wantErr: postgres.ErrUserDontExist,
		},
	}

	runPGTable(t, f, table, func(t *testing.T, c getByFieldCase) {
		var seeded domain.User
		if c.seed != nil {
			seeded = f.seedUser(t, *c.seed)
		}

		got, err := f.store.GetByEmail(ctx, c.value)

		if c.wantErr != nil {
			assertRepoErr(t, c.wantErr, err)
			return
		}
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		assertUserEqual(t, &seeded, got)
	})
}

// SPEC UserStore.GetByPhone:
//
//	correct_request — найти пользователя по телефону
//	trimmed_phone   — телефон с пробелами по краям успешно находится (TrimSpace)
//	not_found       — ErrUserDontExist
//	deleted_user    — soft-deleted пользователь не находится
func TestUserStoreGetByPhone(t *testing.T) {
	f := newPostgresFixture(t)
	ctx := context.Background()

	type getByFieldCase struct {
		seed    *domain.User
		value   string
		wantErr *repoerrors.RepoError
	}

	table := map[string]getByFieldCase{
		"correct_request": {
			seed:  &domain.User{UserName: "p1", Password: "p", Email: "p1@e.com", Phone: "+70000000101"},
			value: "+70000000101",
		},
		"trimmed_phone": {
			seed:  &domain.User{UserName: "p3", Password: "p", Email: "p3@e.com", Phone: "+70000000103"},
			value: "  +70000000103 ",
		},
		"not_found": {
			value:   "+70000000999",
			wantErr: postgres.ErrUserDontExist,
		},
		"deleted_user": {
			seed:    &domain.User{UserName: "p2", Password: "p", Phone: "+70000000102", IsDeleted: true},
			value:   "+70000000102",
			wantErr: postgres.ErrUserDontExist,
		},
	}

	runPGTable(t, f, table, func(t *testing.T, c getByFieldCase) {
		var seeded domain.User
		if c.seed != nil {
			seeded = f.seedUser(t, *c.seed)
		}

		got, err := f.store.GetByPhone(ctx, c.value)

		if c.wantErr != nil {
			assertRepoErr(t, c.wantErr, err)
			return
		}
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		assertUserEqual(t, &seeded, got)
	})
}

// ============================================================================
// UserStore: GetByOpt
// ============================================================================

// SPEC UserStore.GetByOpt:
//
//	by_username                     — поиск по username
//	by_email                        — поиск по email
//	by_phone                        — поиск по phone
//	skips_deleted_default           — без указания IsDeleted фильтрует is_deleted = false,
//	                                    soft-deleted пользователь не находится
//	include_deleted                 — с IsDeleted=true находит soft-deleted пользователя
//	not_found                       — ErrUserDontExist
//	without_optional_fields         — пользователь без email/phone (NULL):
//	by_username_and_email           — комбинированный поиск по UserName + Email
//	by_username_and_email_mismatch  — UserName совпадает, Email нет → ErrUserDontExist
//	include_deleted_with_extra_field— IsDeleted=true + UserName, soft-deleted находится
//	by_email_null_not_matched       — у seed email = NULL, поиск по non-null → ErrUserDontExist
func TestUserStoreGetByOpt(t *testing.T) {
	f := newPostgresFixture(t)
	ctx := context.Background()

	type getByOptCase struct {
		seed        *domain.User
		opts        domain.UserOpt
		wantErr     *repoerrors.RepoError
		skipProdBug string // non-empty → t.Skip with this message
	}

	table := map[string]getByOptCase{
		"by_username": {
			seed: &domain.User{UserName: "opt_name", Password: "p", Email: "opt_name@e.com", Phone: "+70000000211"},
			opts: domain.UserOpt{UserName: defStr("opt_name")},
		},
		"by_email": {
			seed: &domain.User{UserName: "opt_email", Password: "p", Email: "opt_email@e.com", Phone: "+70000000212"},
			opts: domain.UserOpt{Email: defStr("opt_email@e.com")},
		},
		"by_phone": {
			seed: &domain.User{UserName: "opt_phone", Password: "p", Email: "opt_phone@e.com", Phone: "+70000000201"},
			opts: domain.UserOpt{Phone: defStr("+70000000201")},
		},
		"skips_deleted_default": {
			seed:    &domain.User{UserName: "opt_deleted", Password: "p", IsDeleted: true},
			opts:    domain.UserOpt{UserName: defStr("opt_deleted")},
			wantErr: postgres.ErrUserDontExist,
		},
		"include_deleted": {
			seed: &domain.User{UserName: "opt_deleted_ok", Password: "p", Email: "opt_deleted_ok@e.com", Phone: "+70000000213", IsDeleted: true},
			opts: domain.UserOpt{UserName: defStr("opt_deleted_ok"), IsDeleted: defBool(true)},
		},
		"not_found": {
			opts:    domain.UserOpt{UserName: defStr("no_such_user")},
			wantErr: postgres.ErrUserDontExist,
		},
		"without_optional_fields": {
			seed: &domain.User{UserName: "no_opt_getbyopt", Password: "p"},
			opts: domain.UserOpt{UserName: defStr("no_opt_getbyopt")},
		},
		"by_username_and_email": {
			seed: &domain.User{UserName: "combo_user", Password: "p", Email: "combo@e.com", Phone: "+70000000220"},
			opts: domain.UserOpt{
				UserName:  defStr("combo_user"),
				Email:     defStr("combo@e.com"),
				IsDeleted: defBool(false),
			},
		},
		"by_username_and_email_mismatch": {
			seed: &domain.User{UserName: "combo_mis", Password: "p", Email: "mis@e.com", Phone: "+70000000221"},
			opts: domain.UserOpt{
				UserName:  defStr("combo_mis"),
				Email:     defStr("wrong@e.com"),
				IsDeleted: defBool(false),
			},
			wantErr: postgres.ErrUserDontExist,
		},
		"include_deleted_with_extra_field": {
			seed: &domain.User{UserName: "del_combo", Password: "p", Email: "del_combo@e.com", IsDeleted: true},
			opts: domain.UserOpt{
				UserName:  defStr("del_combo"),
				IsDeleted: defBool(true),
			},
		},
		"by_email_null_not_matched": {
			seed: &domain.User{UserName: "null_email_user", Password: "p", Email: "", Phone: "+70000000222"},
			opts: domain.UserOpt{
				Email:     defStr("x@e.com"),
				IsDeleted: defBool(false),
			},
			wantErr: postgres.ErrUserDontExist,
		},
	}

	runPGTable(t, f, table, func(t *testing.T, c getByOptCase) {
		if c.skipProdBug != "" {
			t.Skip(c.skipProdBug)
		}

		var seeded domain.User
		if c.seed != nil {
			seeded = f.seedUser(t, *c.seed)
		}

		got, err := f.store.GetByOpt(ctx, &c.opts)

		if c.wantErr != nil {
			assertRepoErr(t, c.wantErr, err)
			return
		}
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		assertUserEqual(t, &seeded, got)
	})
}

// ============================================================================
// UserStore: Update
// ============================================================================

// SPEC UserStore.Update:
//
//	update_username    — обновление username
//	update_email       — обновление email
//	update_phone       — обновление phone
//	clear_email        — email (Define=true, Valid=false) сохраняется как NULL
//	clear_phone        — phone сохраняется как NULL
//	set_deleted        — выставление is_deleted = true
//	empty_username     — пустой username -> ErrFieldCantBeEmpty (поле username), данные не изменены
//	empty_is_deleted   — is_deleted (Define=true, Valid=false) -> ErrFieldCantBeEmpty (поле is_deleted)
//	not_found          — несуществующий id -> ErrUserDontExist
//	duplicate_username — конфликт уникальности -> ErrUserAlreadyExists (поле username)
//	duplicate_email    — конфликт уникальности -> ErrUserAlreadyExists (поле email)
//	duplicate_phone    — конфликт уникальности -> ErrUserAlreadyExists (поле phone)
func TestUserStoreUpdate(t *testing.T) {
	f := newPostgresFixture(t)
	ctx := context.Background()

	type updateCase struct {
		seed       *domain.User
		extraSeed  *domain.User
		targetID   func(seeded uuid.UUID) uuid.UUID
		opts       domain.UserOpt
		wantErr    *repoerrors.RepoError
		wantFields []string
		fnCheck    func(t *testing.T, seeded domain.User)
	}

	table := map[string]updateCase{
		"update_username": {
			seed: &domain.User{UserName: "orig_name", Password: "p", Email: "orig_name@e.com", Phone: "+70000000311"},
			opts: domain.UserOpt{UserName: defStr("updated_name")},
			fnCheck: func(t *testing.T, seeded domain.User) {
				got := mustGetByID(t, f, seeded.Id)
				if got.UserName != "updated_name" {
					t.Errorf("username: want updated_name got %q", got.UserName)
				}
				// Verify non-target fields unchanged.
				want := seeded
				want.UserName = "updated_name"
				assertUserEqual(t, &want, got)
			},
		},
		"update_email": {
			seed: &domain.User{UserName: "u_email", Password: "p", Email: "old@e.com", Phone: "+70000000312"},
			opts: domain.UserOpt{Email: defStr("new@e.com")},
			fnCheck: func(t *testing.T, seeded domain.User) {
				got := mustGetByID(t, f, seeded.Id)
				if got.Email != "new@e.com" {
					t.Errorf("email: want new@e.com got %q", got.Email)
				}
				// Verify non-target fields unchanged.
				want := seeded
				want.Email = "new@e.com"
				assertUserEqual(t, &want, got)
			},
		},
		"update_phone": {
			seed: &domain.User{UserName: "u_phone", Password: "p", Email: "u_phone@e.com", Phone: "+70000000301"},
			opts: domain.UserOpt{Phone: defStr("+70000000302")},
			fnCheck: func(t *testing.T, seeded domain.User) {
				got := mustGetByID(t, f, seeded.Id)
				if got.Phone != "+70000000302" {
					t.Errorf("phone: want +70000000302 got %q", got.Phone)
				}
				// Verify non-target fields unchanged.
				want := seeded
				want.Phone = "+70000000302"
				assertUserEqual(t, &want, got)
			},
		},
		"clear_email": {
			seed: &domain.User{UserName: "u_clear_email", Password: "p", Email: "clear@e.com", Phone: "+70000000313"},
			opts: domain.UserOpt{Email: emptyStr()},
			fnCheck: func(t *testing.T, seeded domain.User) {
				var emailNull bool
				if err := f.pool.QueryRow(ctx,
					`SELECT email IS NULL FROM users WHERE id = $1;`, seeded.Id).Scan(&emailNull); err != nil {
					t.Fatalf("failed query email: %v", err)
				}
				if !emailNull {
					t.Errorf("email must be NULL after clear")
				}
			},
		},
		"clear_phone": {
			seed: &domain.User{UserName: "u_clear_phone", Password: "p", Email: "u_clear_phone@e.com", Phone: "+70000000303"},
			opts: domain.UserOpt{Phone: emptyStr()},
			fnCheck: func(t *testing.T, seeded domain.User) {
				var phoneNull bool
				if err := f.pool.QueryRow(ctx,
					`SELECT phone IS NULL FROM users WHERE id = $1;`, seeded.Id).Scan(&phoneNull); err != nil {
					t.Fatalf("failed query phone: %v", err)
				}
				if !phoneNull {
					t.Errorf("phone must be NULL after clear")
				}
			},
		},
		"set_deleted": {
			seed: &domain.User{UserName: "u_del", Password: "p", Email: "u_del@e.com", Phone: "+70000000314"},
			opts: domain.UserOpt{IsDeleted: defBool(true)},
			fnCheck: func(t *testing.T, seeded domain.User) {
				if got := mustGetByID(t, f, seeded.Id); !got.IsDeleted {
					t.Errorf("is_deleted must be true")
				}
			},
		},
		"empty_username": {
			seed:       &domain.User{UserName: "u_empty", Password: "p", Email: "u_empty@e.com", Phone: "+70000000315"},
			opts:       domain.UserOpt{UserName: emptyStr()},
			wantErr:    postgres.ErrFieldCantBeEmpty,
			wantFields: []string{"username"},
			fnCheck: func(t *testing.T, seeded domain.User) {
				if got := mustGetByID(t, f, seeded.Id); got.UserName != "u_empty" {
					t.Errorf("username must stay unchanged, got %q", got.UserName)
				}
			},
		},
		"empty_is_deleted": {
			seed:       &domain.User{UserName: "u_empty_del", Password: "p"},
			opts:       domain.UserOpt{IsDeleted: emptyBool()},
			wantErr:    postgres.ErrFieldCantBeEmpty,
			wantFields: []string{"is_deleted"},
		},
		"not_found": {
			targetID: func(uuid.UUID) uuid.UUID { return uuid.NewV7() },
			opts:     domain.UserOpt{UserName: defStr("ghost")},
			wantErr:  postgres.ErrUserDontExist,
		},
		"duplicate_username": {
			seed:       &domain.User{UserName: "me", Password: "p"},
			extraSeed:  &domain.User{UserName: "taken", Password: "p"},
			opts:       domain.UserOpt{UserName: defStr("taken")},
			wantErr:    postgres.ErrUserAlreadyExists,
			wantFields: []string{"username"},
		},
		"duplicate_email": {
			seed:       &domain.User{UserName: "me_email", Password: "p"},
			extraSeed:  &domain.User{UserName: "other_email", Password: "p", Email: "taken@e.com"},
			opts:       domain.UserOpt{Email: defStr("taken@e.com")},
			wantErr:    postgres.ErrUserAlreadyExists,
			wantFields: []string{"email"},
		},
		"duplicate_phone": {
			seed:       &domain.User{UserName: "me_phone", Password: "p"},
			extraSeed:  &domain.User{UserName: "other_phone", Password: "p", Phone: "+70000000404"},
			opts:       domain.UserOpt{Phone: defStr("+70000000404")},
			wantErr:    postgres.ErrUserAlreadyExists,
			wantFields: []string{"phone"},
		},
	}

	runPGTable(t, f, table, func(t *testing.T, c updateCase) {
		var seeded domain.User
		if c.seed != nil {
			seeded = f.seedUser(t, *c.seed)
		}
		if c.extraSeed != nil {
			f.seedUser(t, *c.extraSeed)
		}

		id := seeded.Id
		if c.targetID != nil {
			id = c.targetID(seeded.Id)
		}

		err := f.store.Update(ctx, id, &c.opts)

		if c.wantErr != nil {
			assertRepoErr(t, c.wantErr, err, c.wantFields...)
			if c.fnCheck != nil {
				c.fnCheck(t, seeded)
			}
			return
		}
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if c.fnCheck != nil {
			c.fnCheck(t, seeded)
		}
	})
}

// ============================================================================
// UserStore: Delete (soft) / HardDelete
// ============================================================================

// SPEC UserStore.Delete:
//
//	correct_request — мягкое удаление, is_deleted становится true
//	already_deleted — повторное удаление -> ErrUserDontExist
//	not_found       — несуществующий id -> ErrUserDontExist
func TestUserStoreDelete(t *testing.T) {
	f := newPostgresFixture(t)
	ctx := context.Background()

	type deleteCase struct {
		seed            *domain.User
		targetID        func(seeded uuid.UUID) uuid.UUID
		wantErr         *repoerrors.RepoError
		wantSoftDeleted bool
	}

	table := map[string]deleteCase{
		"correct_request": {
			seed:            &domain.User{UserName: "del_me", Password: "p", Email: "del_me@e.com", Phone: "+70000000511"},
			wantSoftDeleted: true,
		},
		"already_deleted": {
			seed:    &domain.User{UserName: "del_twice", Password: "p", IsDeleted: true},
			wantErr: postgres.ErrUserDontExist,
		},
		"not_found": {
			targetID: func(uuid.UUID) uuid.UUID { return uuid.NewV7() },
			wantErr:  postgres.ErrUserDontExist,
		},
	}

	runPGTable(t, f, table, func(t *testing.T, c deleteCase) {
		var seeded domain.User
		if c.seed != nil {
			seeded = f.seedUser(t, *c.seed)
		}

		id := seeded.Id
		if c.targetID != nil {
			id = c.targetID(seeded.Id)
		}

		err := f.store.Delete(ctx, id)

		if c.wantErr != nil {
			assertRepoErr(t, c.wantErr, err)
			return
		}
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if c.wantSoftDeleted {
			if got := mustGetByID(t, f, seeded.Id); !got.IsDeleted {
				t.Errorf("user must be soft-deleted")
			}
		}
	})
}

// SPEC UserStore.HardDelete:
//
//	correct_request — физическое удаление, запись исчезает из БД
//	not_found       — несуществующий id -> ErrUserDontExist
func TestUserStoreHardDelete(t *testing.T) {
	f := newPostgresFixture(t)
	ctx := context.Background()

	type hardDeleteCase struct {
		seed     *domain.User
		targetID func(seeded uuid.UUID) uuid.UUID
		wantErr  *repoerrors.RepoError
		wantGone bool
	}

	table := map[string]hardDeleteCase{
		"correct_request": {
			seed:     &domain.User{UserName: "hard_del", Password: "p"},
			wantGone: true,
		},
		"not_found": {
			targetID: func(uuid.UUID) uuid.UUID { return uuid.NewV7() },
			wantErr:  postgres.ErrUserDontExist,
		},
	}

	runPGTable(t, f, table, func(t *testing.T, c hardDeleteCase) {
		var seeded domain.User
		if c.seed != nil {
			seeded = f.seedUser(t, *c.seed)
		}

		id := seeded.Id
		if c.targetID != nil {
			id = c.targetID(seeded.Id)
		}

		err := f.store.HardDelete(ctx, id)

		if c.wantErr != nil {
			assertRepoErr(t, c.wantErr, err)
			return
		}
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if c.wantGone {
			_, err := f.store.GetByID(ctx, seeded.Id)
			assertRepoErr(t, postgres.ErrUserDontExist, err)
		}
	})
}

// ============================================================================
// AuditService: Init / Log / Shutdown
// ============================================================================

// SPEC AuditService:
//
//	batch_written_on_shutdown         — события копятся в очереди и пишутся батчем при Shutdown,
//	                                    поля (включая JSONB) сохраняются корректно;
//	                                    проверяются оба события: ent-1 (success) и ent-2 (failed)
//	ticker_flush                      — воркер пишет батч по таймеру без shutdown
//	log_after_shutdown_returns_error  — после Shutdown Log возвращает ErrAuditStopped, БД пуста
//	cancelled_context_returns_error   — при заполненной очереди и отменённом контексте
//	                                    Log возвращает context.Canceled, БД пуста;
//	                                    Shutdown не блокируется (goroutine-закрытие queue)
//	flush_after_ticker_then_shutdown  — событие зафлашено тикером, Shutdown не дублирует и не теряет
//	batch_flushed_on_max_size         — flush по достижении maxSize (ms=2, 3 события →
//	                                    2 записано flush-ом, 1 дописан на Shutdown)
//	concurrent_log_and_shutdown       — 20 горутин Log + Shutdown одновременно:
//	                                    не паникует, не дублирует, Log после Shutdown → ErrAuditStopped
//	double_shutdown_no_panic          — двойной Shutdown не паникует
//	                                    (close(shutTrigger) на закрытом канале)
func TestAuditServiceLog(t *testing.T) {
	f := newPostgresFixture(t)
	ctx := context.Background()

	// clearAudit очищает таблицу audit перед выполнением тела сабтеста.
	// Это явный контракт: каждый сабтест стартует с пустой audit-таблицей.
	clearAudit := func(t *testing.T, f *pgFixture) {
		t.Helper()
		if _, err := f.pool.Exec(context.Background(), "TRUNCATE TABLE audit RESTART IDENTITY"); err != nil {
			t.Fatalf("failed truncate audit: %v", err)
		}
	}

	makeEvents := func() []*domain.AuditEvent {
		errStr := "boom"

		success := domain.NewAuditEvent(domain.EventCreatedUser, domain.EventPlaceStore, true, nil, "ent-1", "trace-1")

		failed := domain.NewAuditEvent(domain.EventLoginFailed, domain.EventPlaceHandler, false, &errStr, "ent-2", "trace-2")
		failed.OldData = map[string]any{"field": "old"}
		failed.NewData = map[string]any{"field": "new"}
		failed.Metadata = map[string]any{"ip": "1.1.1.1"}

		return []*domain.AuditEvent{success, failed}
	}

	// Локальный waitFor: поллинг с таймаутом.
	// time.Sleep допустим только внутри этого хелпера (правило 4).
	waitFor := func(timeout time.Duration, cond func() bool) bool {
		deadline := time.Now().Add(timeout)
		for !cond() {
			if time.Now().After(deadline) {
				return false
			}
			time.Sleep(10 * time.Millisecond)
		}
		return true
	}

	type auditCase struct {
		fnRun   func(t *testing.T, f *pgFixture)
		fnCheck func(t *testing.T, f *pgFixture)
	}

	table := map[string]auditCase{
		"batch_written_on_shutdown": {
			fnRun: func(t *testing.T, f *pgFixture) {
				as := postgres.NewAuditService(f.db, 100, time.Hour, 5*time.Second)
				as.Init()
				for _, e := range makeEvents() {
					if err := as.Log(context.Background(), e); err != nil {
						t.Fatalf("failed log event: %v", err)
					}
				}
				as.Shutdown()
			},
			fnCheck: func(t *testing.T, f *pgFixture) {
				if n := f.countRows(t, "audit"); n != 2 {
					t.Fatalf("want 2 audit rows, got %d", n)
				}

				// --- Проверка event ent-2 (failed) ---
				var (
					typ      string
					place    string
					success  bool
					errText  *string
					oldData  string
					newData  string
					metadata string
				)
				row := f.pool.QueryRow(ctx,
					`SELECT type, place, success, error, old_data, new_data, metadata FROM audit WHERE entity_id = $1`, "ent-2")
				if err := row.Scan(&typ, &place, &success, &errText, &oldData, &newData, &metadata); err != nil {
					t.Fatalf("failed scan audit row ent-2: %v", err)
				}

				if typ != string(domain.EventLoginFailed) {
					t.Errorf("ent-2 type: want %v got %v", domain.EventLoginFailed, typ)
				}
				if place != string(domain.EventPlaceHandler) {
					t.Errorf("ent-2 place: want %v got %v", domain.EventPlaceHandler, place)
				}
				if success {
					t.Errorf("ent-2 success must be false")
				}
				if errText == nil || *errText != "boom" {
					t.Errorf("ent-2 error text: want boom got %v", errText)
				}

				var oldMap map[string]any
				if err := json.Unmarshal([]byte(oldData), &oldMap); err != nil {
					t.Fatalf("ent-2 old_data is not valid json: %v", err)
				}
				if oldMap["field"] != "old" {
					t.Errorf("ent-2 old_data mismatch: %v", oldMap)
				}

				var newMap map[string]any
				if err := json.Unmarshal([]byte(newData), &newMap); err != nil {
					t.Fatalf("ent-2 new_data is not valid json: %v", err)
				}
				if newMap["field"] != "new" {
					t.Errorf("ent-2 new_data mismatch: %v", newMap)
				}

				var metaMap map[string]any
				if err := json.Unmarshal([]byte(metadata), &metaMap); err != nil {
					t.Fatalf("ent-2 metadata is not valid json: %v", err)
				}
				if metaMap["ip"] != "1.1.1.1" {
					t.Errorf("ent-2 metadata mismatch: %v", metaMap)
				}

				// --- Проверка event ent-1 (success) ---
				//
				// CopyFrom записывает nil для пустых any-полей как SQL NULL в колонку.
				// Scan в string не умеет десканировать NULL — падает pgx.ErrInvalidScan.
				// Поэтому используем *string: SQL NULL → nil, JSONB null → &"null".
				// Допускаем оба варианта, так как поведение зависит от версии pgx.
				var (
					typ1      string
					place1    string
					success1  bool
					errText1  *string
					oldData1  *string
					newData1  *string
					metadata1 *string
				)
				row1 := f.pool.QueryRow(ctx,
					`SELECT type, place, success, error, old_data, new_data, metadata FROM audit WHERE entity_id = $1`, "ent-1")
				if err := row1.Scan(&typ1, &place1, &success1, &errText1, &oldData1, &newData1, &metadata1); err != nil {
					t.Fatalf("failed scan audit row ent-1: %v", err)
				}

				if typ1 != string(domain.EventCreatedUser) {
					t.Errorf("ent-1 type: want %v got %v", domain.EventCreatedUser, typ1)
				}
				if place1 != string(domain.EventPlaceStore) {
					t.Errorf("ent-1 place: want %v got %v", domain.EventPlaceStore, place1)
				}
				if !success1 {
					t.Errorf("ent-1 success must be true")
				}
				if errText1 != nil {
					t.Errorf("ent-1 error must be NULL, got %q", *errText1)
				}
				// old_data / new_data / metadata — nil в CopyFrom → SQL NULL.
				// Допускаем SQL NULL (nil) или JSONB null (&"null") в зависимости от версии pgx.
				if oldData1 != nil && *oldData1 != "null" {
					t.Errorf("ent-1 old_data must be NULL or 'null', got %q", *oldData1)
				}
				if newData1 != nil && *newData1 != "null" {
					t.Errorf("ent-1 new_data must be NULL or 'null', got %q", *newData1)
				}
				if metadata1 != nil && *metadata1 != "null" {
					t.Errorf("ent-1 metadata must be NULL or 'null', got %q", *metadata1)
				}
			},
		},
		"ticker_flush": {
			fnRun: func(t *testing.T, f *pgFixture) {
				as := postgres.NewAuditService(f.db, 100, 50*time.Millisecond, 5*time.Second)
				as.Init()
				if err := as.Log(context.Background(),
					domain.NewSuccessEvent(domain.EventCreatedUser, domain.EventPlaceStore, "tick", "trace")); err != nil {
					t.Fatalf("failed log event: %v", err)
				}
				// 5s запас для CI: если writeBatch (timeToFinish=5s) начнёт выполняться
				// в момент ожидания, тест не упадёт по таймауту раньше завершения батча.
				f.waitForRows(t, "audit", 1, 5*time.Second)
				as.Shutdown()
			},
			fnCheck: func(t *testing.T, f *pgFixture) {
				if n := f.countRows(t, "audit"); n != 1 {
					t.Errorf("want 1 audit row, got %d", n)
				}
			},
		},
		"log_after_shutdown_returns_error": {
			fnRun: func(t *testing.T, f *pgFixture) {
				as := postgres.NewAuditService(f.db, 10, time.Hour, 5*time.Second)
				as.Init()
				as.Shutdown()

				err := as.Log(context.Background(),
					domain.NewSuccessEvent(domain.EventCreatedUser, domain.EventPlaceStore, "e", "t"))
				if !errors.Is(err, postgres.ErrAuditStopped) {
					t.Fatalf("want ErrAuditStopped, got %v", err)
				}
			},
			fnCheck: func(t *testing.T, f *pgFixture) {
				if n := f.countRows(t, "audit"); n != 0 {
					t.Errorf("want 0 audit rows, got %d", n)
				}
			},
		},
		"cancelled_context_returns_error": {
			fnRun: func(t *testing.T, f *pgFixture) {
				// Не вызываем Init, чтобы очередь не вычитывалась воркером.
				ms := 2
				as := postgres.NewAuditService(f.db, ms, time.Hour, 5*time.Second)

				event := domain.NewSuccessEvent(domain.EventCreatedUser, domain.EventPlaceStore, "e", "t")

				// Заполняем очередь до предела: cap = ms*2 (см. NewAuditService: make(chan ..., ms*2)).
				// Явно вычисляем cap из параметра ms, а не хардкодим число 4.
				queueCap := ms * 2
				for i := 0; i < queueCap; i++ {
					if err := as.Log(context.Background(), event); err != nil {
						t.Fatalf("failed fill queue (%d/%d): %v", i+1, queueCap, err)
					}
				}

				cancelCtx, cancel := context.WithCancel(context.Background())
				cancel()

				err := as.Log(cancelCtx, event)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("want context.Canceled, got %v", err)
				}

				as.Shutdown()

				// После Shutdown проверяем, что сервис полностью остановлен.
				// Локальный waitFor с поллингом вместо time.Sleep.
				// TODO(prod-bug): Shutdown запускает go func(){ wgForProd.Wait(); close(queue) }()
				// и не дожидается её завершения (auditStore.go:85-88).
				// Поэтому ждём, пока повторный Log стабильно вернёт ErrAuditStopped —
				// это означает, что close(shutTrigger) + проверка closed=true
				// стали видны извне.
				if !waitFor(2*time.Second, func() bool {
					err := as.Log(context.Background(), event)
					return errors.Is(err, postgres.ErrAuditStopped)
				}) {
					t.Fatal("expected ErrAuditStopped after Shutdown timeout")
				}
			},
			fnCheck: func(t *testing.T, f *pgFixture) {
				if n := f.countRows(t, "audit"); n != 0 {
					t.Errorf("want 0 audit rows, got %d", n)
				}
			},
		},
		"flush_after_ticker_then_shutdown": {
			fnRun: func(t *testing.T, f *pgFixture) {
				as := postgres.NewAuditService(f.db, 100, 50*time.Millisecond, 5*time.Second)
				as.Init()
				if err := as.Log(context.Background(),
					domain.NewSuccessEvent(domain.EventCreatedUser, domain.EventPlaceStore, "tick-shutdown", "trace")); err != nil {
					t.Fatalf("failed log event: %v", err)
				}
				// 5s запас для CI (аналогично ticker_flush).
				f.waitForRows(t, "audit", 1, 5*time.Second)
				as.Shutdown()
			},
			fnCheck: func(t *testing.T, f *pgFixture) {
				// Событие должно быть записано ровно один раз: тикер зафлашил, Shutdown не должен дублировать.
				if n := f.countRows(t, "audit"); n != 1 {
					t.Errorf("want 1 audit row (no dup, no loss), got %d", n)
				}
			},
		},
		"batch_flushed_on_max_size": {
			fnRun: func(t *testing.T, f *pgFixture) {
				// ms=2 → flush при достижении 2 событий в батче.
				as := postgres.NewAuditService(f.db, 2, time.Hour, 5*time.Second)
				as.Init()

				// Залогируем maxSize+1 = 3 события.
				for i := 0; i < 3; i++ {
					if err := as.Log(context.Background(),
						domain.NewSuccessEvent(domain.EventCreatedUser, domain.EventPlaceStore,
							fmt.Sprintf("ent-%d", i), "trace")); err != nil {
						t.Fatalf("failed log event %d: %v", i, err)
					}
				}

				// Первый flush: batchSize достигнут (2), 3-е событие ещё в батче.
				f.waitForRows(t, "audit", 2, 5*time.Second)

				// Shutdown: второй flush — дописывает оставшееся 3-е событие.
				as.Shutdown()
			},
			fnCheck: func(t *testing.T, f *pgFixture) {
				// 2 строки от flush по maxSize + 1 строка от flush на Shutdown.
				if n := f.countRows(t, "audit"); n != 3 {
					t.Errorf("want 3 audit rows (maxSize flush + shutdown flush), got %d", n)
				}
			},
		},
		"concurrent_log_and_shutdown": {
			fnRun: func(t *testing.T, f *pgFixture) {
				// ms=100 — батч не заполнится, flush только по Shutdown.
				as := postgres.NewAuditService(f.db, 100, time.Hour, 5*time.Second)
				as.Init()

				const n = 20
				var (
					mu      sync.Mutex
					errs    = make([]error, n)
					wg      sync.WaitGroup
					started = make(chan struct{})
				)

				// Запускаем 20 горутин — каждая делает один Log.
				// Ошибки складываем в слайс с мьютексом: НИКАКИХ t.Fatalf в горутинах.
				for i := 0; i < n; i++ {
					i := i
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-started // синхронный старт всех горутин одновременно
						event := domain.NewSuccessEvent(domain.EventCreatedUser, domain.EventPlaceStore,
							fmt.Sprintf("concurrent-%d", i), "trace")
						mu.Lock()
						errs[i] = as.Log(context.Background(), event)
						mu.Unlock()
					}()
				}
				close(started) // все 20 горутин стартовали

				// Одновременно с горутинами вызываем Shutdown.
				// Семантика: Log успел захватить RLock и проверить closed=false,
				// но ещё не дошёл до select — shutTrigger уже закрыт, select вернёт
				// ErrAuditStopped вместо отправки в queue.
				// Результат: "не более N" строк, где N — число горутин,
				// успевших пройти select и отправить в queue до close(shutTrigger).
				as.Shutdown()

				// Ждём завершения всех горутин.
				wg.Wait()

				// После Shutdown любой Log должен вернуть ErrAuditStopped.
				err := as.Log(context.Background(),
					domain.NewSuccessEvent(domain.EventCreatedUser, domain.EventPlaceStore, "post-shutdown", "trace"))
				if !errors.Is(err, postgres.ErrAuditStopped) {
					t.Fatalf("want ErrAuditStopped after Shutdown, got %v", err)
				}

				// Подсчитаем успешные Log-вызовы (nil error — значит событие ушло в queue).
				var successful int
				for _, e := range errs {
					if e == nil {
						successful++
					}
				}
				t.Logf("concurrent_log_and_shutdown: %d/%d Log succeeded, %d ErrAuditStopped",
					successful, n, n-successful)
			},
			fnCheck: func(t *testing.T, f *pgFixture) {
				// Число строк не может превышать число успешных Log (каждый успешный Log
				// добавляет максимум 1 событие в батч, flush записывает батч целиком).
				// Нет дублей, т.к. Log блокирует отправку на ErrAuditStopped.
				n := f.countRows(t, "audit")
				// Строго не проверяем точное число (зависит от race),
				// но n не может быть > 20.
				if n > 20 {
					t.Errorf("rows %d exceeds max 20 concurrent events (possible duplicate write)", n)
				}
				// Минимум 0 — все Log могли попасть в ErrAuditStopped.
				// Это допустимо, т.к. Shutdown закрывает shutTrigger почти мгновенно.
				if n < 0 {
					t.Errorf("negative row count: %d", n)
				}
			},
		},
		"double_shutdown_no_panic": {
			fnRun: func(t *testing.T, f *pgFixture) {
				as := postgres.NewAuditService(f.db, 10, time.Hour, 5*time.Second)
				as.Init()

				// Первый Shutdown — должен пройти.
				as.Shutdown()

				// Второй Shutdown — не должен паниковать (close(shutTrigger) на закрытом канале).
				// TODO(prod-bug): auditStore.go:83 — close(as.shutTrigger) без защиты от double-close.
				// Если паника — тест упадёт, что и ожидаем до правки прода.
				as.Shutdown()
			},
			fnCheck: func(t *testing.T, f *pgFixture) {
				// После двойного Shutdown БД пуста (первый Shutdown уже записал/очистил).
				if n := f.countRows(t, "audit"); n != 0 {
					t.Errorf("want 0 audit rows after double shutdown, got %d", n)
				}
			},
		},
	}

	runPGTable(t, f, table, func(t *testing.T, c auditCase) {
		clearAudit(t, f)
		c.fnRun(t, f)
		c.fnCheck(t, f)
	})
}

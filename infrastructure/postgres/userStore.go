package postgres

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"user_service/domain"
	"uuid"

	"github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"
)

// TODO add audit service
type UserStore struct {
	db *DataBase
}

func NewUserStore(db *DataBase) *UserStore {
	return &UserStore{
		db: db,
	}
}

func (us *UserStore) GetByID(ctx context.Context, id uuid.UUID) (*domain.User, error) {

	pool := us.db.GetPool()

	rows, err := pool.Query(ctx, `SELECT id, username, pass, email, phone, created_at, is_deleted 
					FROM users
					WHERE id = $1;`, &id)
	if err != nil {
		slog.Error("Failed get user by id", "err", err)
		return nil, err
	}
	defer rows.Close()

	var refEmail *string
	var refPhone *string

	var user domain.User
	if rows.Next() {
		err = rows.Scan(&user.Id, &user.UserName, &user.Password, &refEmail, &refPhone, &user.CreatedAt, &user.IsDeleted)
	} else {
		return nil, ErrUserDontExist
	}

	if err != nil {
		return nil, err
	}

	if refEmail != nil {
		user.Email = *refEmail
	}

	if refPhone != nil {
		user.Phone = *refPhone
	}

	return &user, nil
}

// TODO add custom error when fields empty
func (us *UserStore) Create(ctx context.Context, user *domain.User) (uuid.UUID, error) {

	// nil or string
	var email any
	if user.Email != "" {
		email = user.Email
	} else {
		email = nil
	}

	// nil or string
	var phone any
	if user.Phone != "" {
		phone = user.Phone
	} else {
		phone = nil
	}

	pool := us.db.GetPool()

	var id uuid.UUID
	err := pool.QueryRow(ctx,
		`INSERT INTO users (username, pass, email, phone)
		VALUES ($1, $2, $3, $4)
		RETURNING id;`, &user.UserName, &user.Password, email, phone).Scan(&id)

	if err != nil {
		errUnicViolation := DbErrorFromUnicViolation(err)
		if errUnicViolation != nil {
			return uuid.Nil(), errUnicViolation
		} else {
			return uuid.Nil(), err
		}
	}

	return id, nil
}

func (us *UserStore) Update(ctx context.Context, id uuid.UUID, userOpt *domain.UserOpt) error {

	psql := squirrel.StatementBuilder.PlaceholderFormat(squirrel.Dollar)
	qr := psql.Update("users").Where(squirrel.Eq{"id": id.String()})

	if userOpt.UserName.Define {
		if !userOpt.UserName.Valid {
			err := ErrFieldCantBeEmpty.Clone()
			err.Fields = append(err.Fields, "username")
			return err
		}

		qr = qr.Set("username", userOpt.UserName.Value)
	}

	if userOpt.Email.Define {
		if userOpt.Email.Valid {
			qr = qr.Set("email", userOpt.Email.Value)
		} else {
			qr = qr.Set("email", nil)
		}
	}

	if userOpt.Phone.Define {
		if userOpt.Phone.Valid {
			qr = qr.Set("phone", userOpt.Phone.Value)
		} else {
			qr = qr.Set("phone", nil)
		}
	}

	if userOpt.IsDeleted.Define {
		if !userOpt.IsDeleted.Valid {
			err := ErrFieldCantBeEmpty.Clone()
			err.Fields = append(err.Fields, "is_deleted")
			return err
		}

		qr = qr.Set("is_deleted", userOpt.IsDeleted.Value)
	}

	query, args, err := qr.ToSql()
	if err != nil {
		return ErrConvertQuery.Clone()
	}

	pool := us.db.GetPool()

	res, err := pool.Exec(ctx, query, args...)
	if err != nil {
		errUnicViolation := DbErrorFromUnicViolation(err)
		if errUnicViolation != nil {
			return errUnicViolation
		} else {
			return err
		}
	}

	rows := res.RowsAffected()
	if rows == 0 {
		return ErrUserDontExist
	}

	return nil
}

func (us *UserStore) Delete(ctx context.Context, id uuid.UUID) error {

	pool := us.db.GetPool()
	var exist bool
	err := pool.QueryRow(ctx, `
		UPDATE users 
		SET is_deleted = true 
		WHERE 
			id = $1 AND is_deleted = false 
		RETURNING true;`, id).Scan(&exist)

	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUserDontExist.Clone()
	}

	if err != nil {
		return err
	}

	return nil
}

func (us *UserStore) GetByEmail(ctx context.Context, email string) (*domain.User, error) {

	trEmail := strings.TrimSpace(email)
	pool := us.db.GetPool()

	var user domain.User
	err := pool.QueryRow(ctx,
		`SELECT
			id, username, pass, email, phone, is_deleted, created_at
		FROM users
		WHERE
			email = $1 AND is_deleted = false`, &trEmail).Scan(
		&user.Id, &user.UserName, &user.Password, &user.Email, &user.Phone, &user.IsDeleted, &user.CreatedAt)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserDontExist.Clone()
		} else {
			return nil, err
		}
	}

	return &user, nil
}

func (us *UserStore) GetByPhone(ctx context.Context, phone string) (*domain.User, error) {

	trPhone := strings.TrimSpace(phone)
	pool := us.db.GetPool()

	var user domain.User
	err := pool.QueryRow(ctx,
		`SELECT
			id, username, pass, email, phone, is_deleted, created_at
		FROM users
		WHERE
			phone = $1 AND is_deleted = false`, &trPhone).Scan(
		&user.Id, &user.UserName, &user.Password, &user.Email, &user.Phone, &user.IsDeleted, &user.CreatedAt)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserDontExist.Clone()
		} else {
			return nil, err
		}
	}

	return &user, nil
}

func (us *UserStore) HardDelete(ctx context.Context, id uuid.UUID) error {

	pool := us.db.GetPool()

	result, err := pool.Exec(ctx,
		`DELETE FROM users WHERE id = $1;`, id)
	if err != nil {
		return err
	}

	if result.RowsAffected() == 0 {
		return ErrUserDontExist.Clone()
	}

	return nil
}

func (us *UserStore) GetByOpt(ctx context.Context, userOpt *domain.UserOpt) (*domain.User, error) {

	psql := squirrel.StatementBuilder.PlaceholderFormat(squirrel.Dollar)
	qr := psql.Select("id, username, pass, email, phone, created_at, is_deleted").
		From("users")

	argIndex := 1

	if userOpt.UserName.Define && userOpt.UserName.Valid {
		qr = qr.Where(squirrel.Eq{"username": userOpt.UserName.Value})
		argIndex++
	}

	if userOpt.Email.Define && userOpt.Email.Valid {
		qr = qr.Where(squirrel.Eq{"email": userOpt.Email.Value})
		argIndex++
	}

	if userOpt.Phone.Define && userOpt.Phone.Valid {
		qr = qr.Where(squirrel.Eq{"phone": userOpt.Phone.Value})
		argIndex++
	}

	if userOpt.IsDeleted.Define && userOpt.IsDeleted.Valid {
		qr = qr.Where(squirrel.Eq{"is_deleted": userOpt.IsDeleted.Value})
		argIndex++
	} else {
		qr = qr.Where(squirrel.Eq{"is_deleted": false})
		argIndex++
	}

	query, args, err := qr.ToSql()
	if err != nil {
		return nil, ErrConvertQuery.Clone()
	}

	pool := us.db.GetPool()

	var refEmail *string
	var refPhone *string

	var user domain.User
	err = pool.QueryRow(ctx, query, args...).Scan(
		&user.Id, &user.UserName, &user.Password, &refEmail,
		&refPhone, &user.CreatedAt, &user.IsDeleted)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrUserDontExist.Clone()
		}
		return nil, err
	}

	if refEmail != nil {
		user.Email = *refEmail
	}

	if refPhone != nil {
		user.Phone = *refPhone
	}

	return &user, nil
}

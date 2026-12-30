package domain

import (
	"encoding/json"
	"time"
	"uuid"
)

type EventOutboxType string

const (
	UserCreate EventOutboxType = "user_create"
	UserUpdate EventOutboxType = "user_update"
	UserDelete EventOutboxType = "user_delete"
)

type EventOutbox struct {
	Id            uuid.UUID
	Type          EventOutboxType
	AggregateId   uuid.UUID
	SchemaVersion int
	TraceId       string
	SendOut       time.Time
	Payload       json.RawMessage
}

type UserCreateV1Event struct {
	UserId    uuid.UUID `json:"user_id"`
	Username  string    `json:"username"`
	CreatedAt time.Time `json:"created_at"`
}

type UserUpdateV1Event struct {
	UserId       uuid.UUID `json:"user_id"`
	ChangeFields []string  `json:"change_fields"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type UserDeleteV1Event struct {
	UserId    uuid.UUID `json:"user_id"`
	DeletedAt time.Time `json:"deleted_at"`
}

type UserHardDeleteV1Event struct {
	UserId        uuid.UUID `json:"user_id"`
	HardDeletedAt time.Time `json:"hard_deleted_at"`
}

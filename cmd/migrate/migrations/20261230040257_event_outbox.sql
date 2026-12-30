-- +goose Up
CREATE TABLE event_outbox (
    id UUID PRIMARY KEY DEFAULT uuidv7(),
    type TEXT NOT NULL,
    aggregate_id UUID DEFAULT uuidv7(),
    schema_version INT NOT NULL,
    trace_id TEXT NOT NULL,
    send_out TIMESTAMP,
    payload JSONB
);

-- +goose Down
DROP TABLE IF EXISTS event_outbox;

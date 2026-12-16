-- +goose Up
ALTER TABLE bookings
  ADD COLUMN slot_holder_names TEXT[] NOT NULL DEFAULT '{}';

ALTER TABLE tickets
  ADD COLUMN holder_name TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE tickets
  DROP COLUMN IF EXISTS holder_name;

ALTER TABLE bookings
  DROP COLUMN IF EXISTS slot_holder_names;

-- +goose Up
-- The containers a check's true answer is true of, when its check names
-- them, such as those throttled at their CPU limit: a fix it justifies may
-- change those only.
ALTER TABLE predicate_results ADD COLUMN containers text[] NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE predicate_results DROP COLUMN containers;

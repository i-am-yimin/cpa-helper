-- +goose Up
-- Existing rows retain their original costs. NULL means the stored charge predates multipliers.
ALTER TABLE model_prices ADD COLUMN quota_multiplier NUMERIC NOT NULL DEFAULT 1 CHECK (quota_multiplier >= 0);
ALTER TABLE usage_records ADD COLUMN quota_multiplier NUMERIC NOT NULL DEFAULT 1 CHECK (quota_multiplier >= 0);
ALTER TABLE usage_records ADD COLUMN base_cost_usd NUMERIC;

-- +goose Down
ALTER TABLE usage_records DROP COLUMN base_cost_usd;
ALTER TABLE usage_records DROP COLUMN quota_multiplier;
ALTER TABLE model_prices DROP COLUMN quota_multiplier;

-- +goose Up
-- Conta os leases vencidos de uma exclusão separadamente das falhas comuns,
-- que continuam em attempts. As linhas que já existem começam em zero: o
-- attempts delas mistura os dois casos, e não há como separá-los.
-- +goose StatementBegin
ALTER TABLE media_deletions
    ADD COLUMN expired_leases smallint NOT NULL DEFAULT 0;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE media_deletions
    DROP COLUMN expired_leases;
-- +goose StatementEnd

-- +goose Up
-- Schema mínimo do worker. Os índices, as restrições e os gatilhos que
-- sustentam as filas são os mesmos do projeto de origem (docs/origem.md).

-- +goose StatementBegin
CREATE TYPE clip_status AS ENUM ('uploading', 'published', 'failed');
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TYPE media_status AS ENUM ('awaiting_upload', 'queued', 'transcoding', 'ready', 'failed');
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TYPE transcode_job_status AS ENUM ('queued', 'running', 'succeeded', 'failed');
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TYPE media_deletion_status AS ENUM ('queued', 'running', 'failed');
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TABLE clips (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    status        clip_status NOT NULL DEFAULT 'uploading',
    published_at  timestamptz,
    deleted_at    timestamptz,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);
-- +goose StatementEnd

-- Uma linha por clipe: o que existe no storage e o estado da mídia.
-- +goose StatementBegin
CREATE TABLE media_assets (
    clip_id                uuid PRIMARY KEY REFERENCES clips (id) ON DELETE CASCADE,
    status                 media_status NOT NULL DEFAULT 'awaiting_upload',
    storage_prefix         text NOT NULL,
    source_key             text,
    source_bytes           bigint,
    mezzanine_key          text,
    mezzanine_bytes        bigint,
    mezzanine_from_source  boolean NOT NULL DEFAULT false,
    hls_master_key         text,
    poster_key             text,
    total_bytes            bigint NOT NULL DEFAULT 0,
    width                  int,
    height                 int,
    fps                    int,
    duration_seconds       int,
    error_message          text,
    ready_at               timestamptz,
    created_at             timestamptz NOT NULL DEFAULT now(),
    updated_at             timestamptz NOT NULL DEFAULT now(),
    video_codec            text NOT NULL DEFAULT 'h264'
        CHECK (video_codec IN ('h264', 'av1')),
    audio_track_count      int NOT NULL DEFAULT 0
        CHECK (audio_track_count >= 0)
);
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TABLE media_renditions (
    clip_id        uuid NOT NULL REFERENCES media_assets (clip_id) ON DELETE CASCADE,
    name           text NOT NULL,
    width          int NOT NULL,
    height         int NOT NULL,
    fps            int NOT NULL,
    bandwidth_bps  int NOT NULL,
    playlist_key   text NOT NULL,
    bytes          bigint NOT NULL,
    PRIMARY KEY (clip_id, name)
);
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TABLE transcode_jobs (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    clip_id           uuid NOT NULL REFERENCES clips (id) ON DELETE CASCADE,
    status            transcode_job_status NOT NULL DEFAULT 'queued',
    trim_start_ms     int,
    trim_end_ms       int,
    attempts          smallint NOT NULL DEFAULT 0,
    progress          smallint NOT NULL DEFAULT 0 CHECK (progress BETWEEN 0 AND 100),
    run_after         timestamptz NOT NULL DEFAULT now(),
    locked_by         text,
    lease_expires_at  timestamptz,
    last_error        text,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now()
);
-- +goose StatementEnd

-- +goose StatementBegin
CREATE INDEX transcode_jobs_claim_idx ON transcode_jobs (run_after)
    WHERE status = 'queued';
-- +goose StatementEnd
-- +goose StatementBegin
CREATE INDEX transcode_jobs_queue_position_idx ON transcode_jobs (created_at, id)
    WHERE status = 'queued';
-- +goose StatementEnd

-- No máximo um job ativo por clipe.
-- +goose StatementBegin
CREATE UNIQUE INDEX transcode_jobs_active_per_clip_idx ON transcode_jobs (clip_id)
    WHERE status IN ('queued', 'running');
-- +goose StatementEnd

-- Acorda workers ociosos na hora, sem esperar o poll de 15s. O conteúdo da
-- notificação é só informativo: quem decide o dono do job é o SKIP LOCKED,
-- então uma notificação perdida ou repetida não causa problema.
-- +goose StatementBegin
CREATE FUNCTION notify_transcode_job_queued() RETURNS trigger AS $$
BEGIN
    PERFORM pg_notify('transcode_jobs', NEW.id::text);
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER transcode_jobs_notify_insert
    AFTER INSERT ON transcode_jobs
    FOR EACH ROW EXECUTE FUNCTION notify_transcode_job_queued();
-- +goose StatementEnd
-- Cobre também o job que volta para a fila por UPDATE (nova tentativa,
-- liberação ou reaper).
-- +goose StatementBegin
CREATE TRIGGER transcode_jobs_notify_update
    AFTER UPDATE ON transcode_jobs
    FOR EACH ROW
    WHEN (NEW.status = 'queued')
    EXECUTE FUNCTION notify_transcode_job_queued();
-- +goose StatementEnd

-- Fila de remoção de prefixos do storage. Não há status de sucesso: a linha
-- é apagada quando a remoção termina. clip_id é só informativo, sem chave
-- estrangeira.
-- +goose StatementBegin
CREATE TABLE media_deletions (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    clip_id           uuid,
    bucket            text NOT NULL,
    prefix            text NOT NULL,
    attempts          smallint NOT NULL DEFAULT 0,
    run_after         timestamptz NOT NULL DEFAULT now(),
    last_error        text,
    created_at        timestamptz NOT NULL DEFAULT now(),
    status            media_deletion_status NOT NULL DEFAULT 'queued',
    locked_by         text,
    lease_expires_at  timestamptz
);
-- +goose StatementEnd
-- +goose StatementBegin
CREATE INDEX media_deletions_due_idx ON media_deletions (run_after);
-- +goose StatementEnd
-- +goose StatementBegin
CREATE INDEX media_deletions_claim_idx ON media_deletions (run_after)
    WHERE status = 'queued';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE media_deletions;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TABLE transcode_jobs;
-- +goose StatementEnd
-- +goose StatementBegin
DROP FUNCTION notify_transcode_job_queued();
-- +goose StatementEnd
-- +goose StatementBegin
DROP TABLE media_renditions;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TABLE media_assets;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TABLE clips;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TYPE media_deletion_status;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TYPE transcode_job_status;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TYPE media_status;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TYPE clip_status;
-- +goose StatementEnd

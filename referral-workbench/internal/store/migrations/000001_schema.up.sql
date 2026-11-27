-- The application's schema: coordinator reviews and the record of task-creation attempts.

-- One coordinator review per referral per clinic.
-- The primary key makes the clinic part of every lookup, so one clinic can never read another's row.
CREATE TABLE reviews (
    clinic_id   text        NOT NULL,
    referral_id text        NOT NULL,
    status      text        NOT NULL CHECK (status IN ('in_progress', 'reviewed')),
    note        text        NOT NULL DEFAULT '' CHECK (char_length(note) <= 4000),
    version     integer     NOT NULL DEFAULT 1, -- counts saves; informational, not checked on write
    updated_by  text        NOT NULL,
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (clinic_id, referral_id)
);

-- One row per attempt to create a follow-up task. The row is written BEFORE the platform is
-- called, so a task saved at the platform whose response was lost can always be found and retried.
--
-- The operation key belongs to one user in one clinic, like the platform's own keys, so the primary key is
-- (clinic_id, user_id, idempotency_key). The title and note are kept so a retry can be checked against the
-- original: the same key with different content is a conflict.
--
-- state: pending   sent or about to be sent; no answer recorded yet
--        uncertain the platform did not say whether the task was saved; retry with the same key
--        confirmed the platform returned a receipt (task_id is set)
--        rejected  the platform refused it (for example validation); nothing was created
CREATE TABLE task_operations (
    clinic_id       text        NOT NULL,
    user_id         text        NOT NULL,
    idempotency_key text        NOT NULL,
    referral_id     text        NOT NULL,
    title           text        NOT NULL,
    note            text        NOT NULL,
    state           text        NOT NULL CHECK (state IN ('pending', 'uncertain', 'confirmed', 'rejected')),
    task_id         text,
    task_created_at text,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (clinic_id, user_id, idempotency_key),
    -- a task id exists exactly when the operation is confirmed
    CHECK ((state = 'confirmed') = (task_id IS NOT NULL))
);

CREATE INDEX task_operations_by_referral ON task_operations (clinic_id, referral_id);

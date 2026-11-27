-- Removes all application data. It leaves the migration history alone, so the schema stays recorded as applied.
-- Add each new application table to this list.
TRUNCATE TABLE reviews, task_operations;

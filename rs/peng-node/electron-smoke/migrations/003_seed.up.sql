-- peng:foreign_keys off
ALTER TABLE notes ADD COLUMN created_at TEXT;
INSERT INTO notes (body) VALUES ('hello from electron');

CREATE TABLE tags (
    id      INTEGER PRIMARY KEY,
    note_id INTEGER NOT NULL REFERENCES notes (id),
    tag     TEXT NOT NULL
);
CREATE INDEX tags_note ON tags (note_id);

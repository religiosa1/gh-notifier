-- External-content FTS index for the list search, kept in sync by triggers.
-- The trigram tokenizer is case-insensitive by default.
CREATE VIRTUAL TABLE items_fts USING fts5(
  owner, repo, title, content='items', content_rowid='id', tokenize='trigram'
);
INSERT INTO items_fts(items_fts) VALUES ('rebuild');

CREATE TRIGGER items_fts_insert AFTER INSERT ON items BEGIN
  INSERT INTO items_fts(rowid, owner, repo, title) VALUES (new.id, new.owner, new.repo, new.title);
END;

CREATE TRIGGER items_fts_delete AFTER DELETE ON items BEGIN
  INSERT INTO items_fts(items_fts, rowid, owner, repo, title) VALUES ('delete', old.id, old.owner, old.repo, old.title);
END;

CREATE TRIGGER items_fts_update AFTER UPDATE OF owner, repo, title ON items BEGIN
  INSERT INTO items_fts(items_fts, rowid, owner, repo, title) VALUES ('delete', old.id, old.owner, old.repo, old.title);
  INSERT INTO items_fts(rowid, owner, repo, title) VALUES (new.id, new.owner, new.repo, new.title);
END;

CREATE TABLE users (id bigint PRIMARY KEY, name text NOT NULL);
CREATE TABLE posts (
 id bigint PRIMARY KEY, title text NOT NULL, slug text NOT NULL UNIQUE,
 content text NOT NULL, summary text, published boolean NOT NULL, views bigint NOT NULL,
 user_id bigint NOT NULL REFERENCES users(id), created_at timestamptz NOT NULL,
 updated_at timestamptz NOT NULL, deleted_at timestamptz
);
INSERT INTO users VALUES (10,'alice'),(20,'bob');
INSERT INTO posts VALUES
 (1,'alpha','one','body',NULL,false,0,10,'2026-01-01Z','2026-01-01Z',NULL),
 (2,'alpha','two','body','detail',true,9007199254740993,20,'2026-01-01Z','2026-01-01Z',NULL),
 (3,'deleted','three','body',NULL,true,3,10,'2026-01-01Z','2026-01-01Z','2026-01-02Z'),
 (9007199254740993,'beta','four','body',NULL,false,7,10,'2026-01-01Z','2026-01-01Z',NULL);

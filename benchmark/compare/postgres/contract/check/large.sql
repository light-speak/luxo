-- This synthetic warm-query corpus is independent of the small contract dataset.
TRUNCATE posts, users;
INSERT INTO users (id, name)
 SELECT i, 'user-' || lpad(i::text, 2, '0') FROM generate_series(1,16) AS i;
INSERT INTO posts (id,title,slug,content,summary,published,views,user_id,created_at,updated_at,deleted_at)
 SELECT i, 'post-' || lpad(i::text,3,'0'), 'slug-' || i,
 repeat('界',1024), CASE WHEN i % 2 = 0 THEN '摘要' ELSE NULL END,
 i % 2 = 0, 9007199254740992::bigint + i, ((i-1) % 16) + 1,
 '2026-01-01Z'::timestamptz, '2026-01-01Z'::timestamptz, NULL
 FROM generate_series(1,128) AS i;
ANALYZE users;
ANALYZE posts;

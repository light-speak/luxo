-- Keep the large corpus's schema, indexes, row count and sort order. Vary body
-- lengths and author skew to exercise TOAST and batched author lookup.
UPDATE posts
 SET user_id = CASE WHEN id % 10 < 6 THEN 1 ELSE id % 15 + 2 END,
     content = (
       SELECT string_agg(md5(posts.id::text || ':' || chunk::text), '' ORDER BY chunk)
       FROM generate_series(1, CASE
           WHEN posts.id % 10 < 2 THEN 3
           WHEN posts.id % 10 < 6 THEN 16
           WHEN posts.id % 10 < 9 THEN 64
           ELSE 192 END) AS chunk
     );
ANALYZE posts;

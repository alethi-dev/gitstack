-- name: GetVouchAccounts :many
-- The accounts a trust list's entries name: by GitHub login, lowercased
-- by the caller and compared to lower(github_login)
-- (users_by_lower_github_login), or by handle, which is stored lowercased.
-- Query comments stay ASCII (sqlc miscounts multibyte offsets).
SELECT ulid, handle, github_id, github_login, github_avatar_url
FROM users
WHERE (github_login <> '' AND lower(github_login) = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(logins)::json))))
   OR handle = ANY(ARRAY(SELECT json_array_elements_text(sqlc.arg(handles)::json)))
ORDER BY handle;

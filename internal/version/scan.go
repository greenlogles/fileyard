package version

import (
	"database/sql"

	"github.com/greenlogles/fileyard/internal/db"
)

type nullString = sql.NullString

func scanVersions(rows *sql.Rows) ([]Version, error) {
	var out []Version
	for rows.Next() {
		var (
			v         Version
			createdAt int64
			createdBy sql.NullString
			method    string
		)
		if err := rows.Scan(&v.ID, &v.SpaceID, &v.Path, &v.Size, &v.Hash,
			&method, &createdAt, &createdBy); err != nil {
			return nil, err
		}
		v.Method = Method(method)
		v.CreatedAt = db.ToTime(createdAt)
		v.CreatedBy = createdBy.String
		out = append(out, v)
	}
	return out, rows.Err()
}

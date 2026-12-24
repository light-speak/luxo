package generated

import (
	"bytes"
	"encoding/base64"
	"testing"

	luxocrypto "github.com/light-speak/luxo/pkg/lux/crypto"
	"github.com/light-speak/luxo/pkg/lux/dataloader"
	"github.com/light-speak/luxo/pkg/lux/pg"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

func TestProjectedStorage(t *testing.T) {
	t.Setenv("LUXO_FIELD_ENCRYPTION_KEY_FILE", "")
	t.Setenv("LUXO_FIELD_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{17}, 32)))
	ctx := t.Context()
	db, err := pg.NewDB(ctx, fixturePostgresConnection(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	code, err := luxocrypto.SealField("vaults.secret_code", "AC-17")
	if err != nil {
		t.Fatal(err)
	}
	note, err := luxocrypto.SealField("vaults.note", "private")
	if err != nil {
		t.Fatal(err)
	}
	err = db.Tx(ctx, func(tx *pg.DB) error {
		if _, err := pg.Exec(ctx, tx, "CREATE TEMP TABLE vaults (id bigint PRIMARY KEY, secret_code text NOT NULL, note text, label text NOT NULL) ON COMMIT DROP"); err != nil {
			return err
		}
		if _, err := pg.Exec(ctx, tx, "INSERT INTO vaults VALUES (1,$1,$2,'first'), (2,$1,NULL,'second'), (3,'invalid',NULL,'third')", code, note); err != nil {
			return err
		}
		app := NewFromDB(tx)
		cfg := dataloader.DefaultConfig()
		cfg.MaxBatch = 1
		app.SetLoaders(NewDefaultLoaders(app, cfg))
		fields := []*selection.Field{{Name: "secretCode"}, {Name: "note"}}
		first, err := app.loaders.ExtendVault.Load(ctx, 1, fields)
		if err != nil {
			return err
		}
		if first == nil || first.SecretCode != "AC-17" || first.Note == nil || *first.Note != "private" || first.Label != "" {
			t.Error("embedded projection did not return selected logical values")
		}
		second, err := app.loaders.ExtendVault.Load(ctx, 2, fields)
		if err != nil {
			return err
		}
		if second == nil || second.Note != nil || second.SecretCode != "AC-17" {
			t.Error("nullable projection did not preserve NULL")
		}
		named, err := app.loaders.VaultByLabel.Load(ctx, "first", fields)
		if err != nil {
			return err
		}
		if len(named) != 1 || named[0].SecretCode != "AC-17" || named[0].Note == nil || *named[0].Note != "private" {
			t.Error("named projection did not return logical values")
		}
		label, err := app.loaders.ExtendVault.Load(ctx, 3, []*selection.Field{{Name: "label"}})
		if err != nil {
			return err
		}
		if label == nil || label.Label != "third" || label.SecretCode != "" {
			t.Error("projected an unselected secret")
		}
		if row, err := app.loaders.ExtendVault.Load(ctx, 3, fields); err == nil || row != nil {
			t.Error("returned an invalid storage value")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// BenchmarkProjectionRead measures one generated read with the real PG scanner.
// Run via LUXO_GENERATED_BENCHMARK=BenchmarkProjectionRead go test -run '^TestEncryptedOwnerProjection$' -v .
func BenchmarkProjectionRead(b *testing.B) {
	b.Setenv("LUXO_FIELD_ENCRYPTION_KEY_FILE", "")
	b.Setenv("LUXO_FIELD_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{17}, 32)))
	db, err := pg.NewDB(b.Context(), fixturePostgresConnection(b))
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	const plain = "AC-17"
	code, err := luxocrypto.SealField("vaults.secret_code", plain)
	if err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct{ name, query, value string }{
		{"unselected", "SELECT 1::bigint AS id, $1::text AS label", plain},
		{"selected", "SELECT 1::bigint AS id, $1::text AS secret_code", code},
	} {
		b.Run(tc.name, func(b *testing.B) {
			ctx := b.Context()
			b.ReportAllocs()
			for b.Loop() {
				v, err := pg.QueryRow(ctx, db, scanVault, tc.query, tc.value)
				if err != nil || v == nil || v.Id != 1 || (tc.name == "selected" && v.SecretCode != plain) || (tc.name == "unselected" && v.Label != plain) {
					b.Fatal("incorrect projected value", err)
				}
			}
		})
	}
}

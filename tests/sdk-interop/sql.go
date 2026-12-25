package main

import (
	_ "embed"
	"fmt"

	"github.com/light-speak/luxo/pkg/lockfile"
)

//go:embed sql.luxo
var fixtureSQLSchema string

//go:embed sql_server.go.txt
var fixtureSQLServer []byte

func generateSQLFixture(out string) error {
	const setup = "CREATE TABLE products(id bigint PRIMARY KEY,name text,price bigint,description text,secret bigint); INSERT INTO products SELECT 9007199254740992+i,'item-'||i,i,repeat('x',4096),i FROM generate_series(1,128) i"
	// Keep the full-row control independent of Luxo query optimization.
	const initialize = `package main
import "context"
type fullRowControl struct { app *App }
func (c fullRowControl) FullRows(ctx context.Context) ([]*Product, error) {
    return c.app.Product.Where().All(ctx)
}
func configureSQLApp(app *App) { app.Resolver = fullRowControl{app} }
`
	return generateSQLFixtureWithSetup(out, fixtureSQLSchema, setup, []byte(initialize))
}

func generateSQLFixtureWithSetup(out, source, setup string, appSetup []byte) error {
	if err := validateOutput(out); err != nil {
		return err
	}
	files, err := compileWithLock(source, "", lockfile.New(), "proxyHandler")
	if err != nil {
		return err
	}
	files["main.go"] = fixtureSQLServer
	files["fixture_setup.go"] = fmt.Appendf(nil, "package main\nconst fixtureSetupSQL = %q\n", setup)
	if appSetup == nil {
		appSetup = []byte("package main\nfunc configureSQLApp(*App) {}\n")
	}
	files["fixture_app.go"] = appSetup
	return writeFixtureFiles(out, files)
}

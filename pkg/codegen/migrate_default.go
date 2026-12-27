package codegen

import (
	"github.com/light-speak/luxo/internal/defaultvalue"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux"
)

func columnDefault(field *ast.FieldDecl) (lux.ColumnDefault, error) {
	return defaultvalue.Column(field)
}

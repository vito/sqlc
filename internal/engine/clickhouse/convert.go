package clickhouse

import (
	"log"
	"strconv"
	"strings"

	chast "github.com/sqlc-dev/doubleclick/ast"

	"github.com/sqlc-dev/sqlc/internal/debug"
	"github.com/sqlc-dev/sqlc/internal/sql/ast"
	"github.com/sqlc-dev/sqlc/internal/sql/catalog"
)

type cc struct {
	paramCount    int
	paramNames    map[string]int // maps parameter names to their assigned numbers
	subqueryCount int
	catalog       interface{} // *catalog.Catalog - using interface{} to avoid circular imports
}

func todo(n chast.Node) *ast.TODO {
	if debug.Active {
		log.Printf("clickhouse.convert: Unsupported AST node type %T\n", n)
		log.Printf("clickhouse.convert: This node type may not be fully supported yet. Consider using different query syntax or filing an issue.\n")
	}
	return &ast.TODO{}
}

// identifier preserves the case of identifiers as ClickHouse is case-sensitive
// for table, column, and schema names
func identifier(id string) string {
	return id
}

// normalizeFunctionName normalizes function names to lowercase for comparison
// ClickHouse function names are case-insensitive, so we normalize them for lookups
func normalizeFunctionName(name string) string {
	return strings.ToLower(name)
}

func NewIdentifier(t string) *ast.String {
	return &ast.String{Str: identifier(t)}
}

// getCatalog safely casts the interface{} catalog to a *catalog.Catalog
func (c *cc) getCatalog() *catalog.Catalog {
	if c.catalog == nil {
		return nil
	}
	cat, ok := c.catalog.(*catalog.Catalog)
	if !ok {
		return nil
	}
	return cat
}

// registerFunctionInCatalog registers or updates a function in the catalog with the given return type
func (c *cc) registerFunctionInCatalog(funcName string, returnType *ast.TypeName) {
	cat := c.getCatalog()
	if cat == nil {
		return
	}

	// Find the default schema
	var schema *catalog.Schema
	for _, s := range cat.Schemas {
		if s.Name == cat.DefaultSchema {
			schema = s
			break
		}
	}
	if schema == nil {
		return
	}

	// Check if function already exists
	for i, f := range schema.Funcs {
		if strings.ToLower(f.Name) == strings.ToLower(funcName) {
			// Update existing function
			schema.Funcs[i].ReturnType = returnType
			return
		}
	}

	// Add new function
	schema.Funcs = append(schema.Funcs, &catalog.Function{
		Name:       strings.ToLower(funcName),
		ReturnType: returnType,
	})
}

// findColumnTypeInCatalog searches all tables in the catalog for a column and returns its type
// This is used for unqualified column references (no table prefix)
// Returns the type of the first matching column found, or empty string if not found
// If multiple tables have the same column name, this is ambiguous but we return the first match
// (relying on the query to be syntactically valid from ClickHouse's perspective)
// Column names are case-sensitive in ClickHouse
func (c *cc) findColumnTypeInCatalog(columnName string) string {
	cat := c.getCatalog()
	if cat == nil {
		return ""
	}

	// Search all schemas
	for _, schema := range cat.Schemas {
		if schema == nil || schema.Tables == nil {
			continue
		}
		// Search all tables in this schema
		for _, table := range schema.Tables {
			if table == nil || table.Columns == nil {
				continue
			}
			// Search all columns in this table
			// Column names are case-sensitive
			for _, col := range table.Columns {
				if col.Name == columnName {
					return col.Type.Name
				}
			}
		}
	}

	return ""
}

// extractTypeFromColumnRef extracts the type of a column reference from the catalog
// Returns empty string if the column cannot be resolved
// Column names are case-sensitive in ClickHouse
func (c *cc) extractTypeFromColumnRef(colRef *ast.ColumnRef) string {
	if colRef == nil || colRef.Fields == nil || len(colRef.Fields.Items) == 0 {
		return ""
	}

	cat := c.getCatalog()
	if cat == nil {
		return ""
	}

	// Extract the parts of the column reference
	var parts []string
	for _, item := range colRef.Fields.Items {
		if s, ok := item.(*ast.String); ok {
			parts = append(parts, s.Str)
		}
	}

	if len(parts) == 0 {
		return ""
	}

	// Try to resolve: table.column or just column
	var tableName, columnName string
	if len(parts) == 2 {
		tableName = parts[0]
		columnName = parts[1]
	} else if len(parts) == 1 {
		columnName = parts[0]
		// Unqualified column - search all tables in all schemas
		return c.findColumnTypeInCatalog(columnName)
	} else {
		return ""
	}

	// Qualified table.column - look up the specific table
	tableRef := &ast.TableName{Name: tableName}
	table, err := cat.GetTable(tableRef)
	if err != nil {
		return ""
	}

	// Find the column - case-sensitive comparison
	for _, col := range table.Columns {
		if col.Name == columnName {
			return col.Type.Name
		}
	}

	return ""
}

// convert converts a ClickHouse AST statement to a sqlc AST node
func (c *cc) convert(node chast.Statement) ast.Node {
	if node == nil {
		return nil
	}

	switch n := node.(type) {
	case *chast.SelectQuery:
		result := c.convertSelectQuery(n)
		if debug.Active {
			if stmt, ok := result.(*ast.SelectStmt); ok && stmt != nil && stmt.TargetList != nil {
				isUnion := len(stmt.TargetList.Items) == 0 && stmt.Larg != nil
				log.Printf("[DEBUG] clickhouse.convert: SelectQuery converted, isUnion=%v, targets=%d", isUnion, len(stmt.TargetList.Items))
			}
		}
		return result
	case *chast.SelectWithUnionQuery:
		return c.convertSelectWithUnionQuery(n)
	case *chast.InsertQuery:
		return c.convertInsertQuery(n)
	case *chast.CreateQuery:
		return c.convertCreateQuery(n)
	case *chast.AlterQuery:
		return c.convertAlterQuery(n)
	case *chast.DropQuery:
		return c.convertDropQuery(n)
	case *chast.TruncateQuery:
		return c.convertTruncateQuery(n)
	case *chast.OptimizeQuery:
		return c.convertOptimizeQuery(n)
	case *chast.DescribeQuery:
		return c.convertDescribeQuery(n)
	case *chast.ExplainQuery:
		return c.convertExplainQuery(n)
	case *chast.ShowQuery:
		return c.convertShowQuery(n)
	default:
		return todo(n)
	}
}

// convertExpr converts a ClickHouse AST expression to a sqlc AST node
func (c *cc) convertExpr(node chast.Expression) ast.Node {
	if node == nil {
		return nil
	}

	switch n := node.(type) {
	case *chast.Identifier:
		return c.convertIdentifier(n)
	case *chast.Literal:
		return c.convertLiteral(n)
	case *chast.FunctionCall:
		return c.convertFunctionCall(n)
	case *chast.BinaryExpr:
		return c.convertBinaryExpr(n)
	case *chast.UnaryExpr:
		return c.convertUnaryExpr(n)
	case *chast.CastExpr:
		return c.convertCastExpr(n)
	case *chast.CaseExpr:
		return c.convertCaseExpr(n)
	case *chast.IsNullExpr:
		return c.convertIsNullExpr(n)
	case *chast.TernaryExpr:
		return c.convertTernaryExpr(n)
	case *chast.ArrayAccess:
		return c.convertArrayAccess(n)
	case *chast.Parameter:
		return c.convertParameter(n)
	case *chast.Subquery:
		return c.convertSubquery(n)
	case *chast.Asterisk:
		return c.convertAsterisk(n)
	case *chast.TableIdentifier:
		return c.convertTableIdentifier(n)
	case *chast.AliasedExpr:
		return c.convertAliasedExpr(n)
	case *chast.BetweenExpr:
		return c.convertBetweenExpr(n)
	case *chast.InExpr:
		return c.convertInExpr(n)
	case *chast.LikeExpr:
		return c.convertLikeExpr(n)
	case *chast.IntervalExpr:
		return c.convertIntervalExpr(n)
	case *chast.ExtractExpr:
		return c.convertExtractExpr(n)
	case *chast.Lambda:
		return c.convertLambda(n)
	case *chast.WithElement:
		return c.convertWithElement(n)
	case *chast.ColumnsMatcher:
		return c.convertColumnsMatcher(n)
	default:
		return todo(n)
	}
}

func (c *cc) convertSelectQuery(stmt *chast.SelectQuery) ast.Node {
	selectStmt := &ast.SelectStmt{
		TargetList:   c.convertColumns(stmt.Columns),
		FromClause:   c.convertTablesInSelectQuery(stmt.From),
		WhereClause:  c.convertExpr(stmt.Where),
		GroupClause:  c.convertExprList(stmt.GroupBy),
		HavingClause: c.convertExpr(stmt.Having),
		SortClause:   c.convertOrderByElements(stmt.OrderBy),
		WithClause:   c.convertWithExprs(stmt.With),
	}

	// Handle ARRAY JOIN by integrating it into the FROM clause
	if stmt.ArrayJoin != nil {
		selectStmt.FromClause = c.mergeArrayJoinIntoFrom(selectStmt.FromClause, stmt.ArrayJoin)
	}

	// Handle DISTINCT
	if stmt.Distinct {
		selectStmt.DistinctClause = &ast.List{Items: []ast.Node{}}
	}

	// Handle LIMIT
	if stmt.Limit != nil {
		selectStmt.LimitCount = c.convertExpr(stmt.Limit)
	}
	if stmt.Offset != nil {
		selectStmt.LimitOffset = c.convertExpr(stmt.Offset)
	}

	return selectStmt
}

// convertSelectWithUnionQuery handles SELECT ... UNION ... queries
func (c *cc) convertSelectWithUnionQuery(stmt *chast.SelectWithUnionQuery) ast.Node {
	if stmt == nil || len(stmt.Selects) == 0 {
		return &ast.TODO{}
	}

	// Single SELECT without union
	if len(stmt.Selects) == 1 {
		return c.convert(stmt.Selects[0])
	}

	// Build chain of UNION operations
	// Start with the first SELECT
	result := c.convert(stmt.Selects[0])

	for i := 1; i < len(stmt.Selects); i++ {
		rightStmt := c.convert(stmt.Selects[i])

		wrapperStmt := &ast.SelectStmt{
			TargetList: &ast.List{},
			FromClause: &ast.List{},
			Op:         ast.Union,
			Larg:       result.(*ast.SelectStmt),
			Rarg:       rightStmt.(*ast.SelectStmt),
		}

		// Determine if this is UNION ALL or UNION DISTINCT
		if i-1 < len(stmt.UnionModes) {
			mode := stmt.UnionModes[i-1]
			wrapperStmt.All = (mode == "ALL" || stmt.UnionAll)
		} else {
			wrapperStmt.All = stmt.UnionAll
		}

		result = wrapperStmt
	}

	return result
}

// convertColumns converts SELECT column expressions to target list
func (c *cc) convertColumns(columns []chast.Expression) *ast.List {
	list := &ast.List{Items: []ast.Node{}}
	for _, col := range columns {
		list.Items = append(list.Items, c.convertColumnToResTarget(col))
	}
	return list
}

// convertColumnToResTarget converts a single column expression to a ResTarget
func (c *cc) convertColumnToResTarget(expr chast.Expression) *ast.ResTarget {
	if expr == nil {
		return &ast.ResTarget{Val: &ast.TODO{}}
	}

	var name *string
	var val ast.Node

	// Handle Identifier with Alias (new parser stores alias in Identifier)
	if ident, ok := expr.(*chast.Identifier); ok {
		val = c.convertExpr(expr)
		if ident.Alias != "" {
			aliasName := identifier(ident.Alias)
			name = &aliasName
		} else if len(ident.Parts) > 0 {
			lastName := identifier(ident.Parts[len(ident.Parts)-1])
			name = &lastName
		}
	} else if aliased, ok := expr.(*chast.AliasedExpr); ok {
		// Handle explicit AliasedExpr
		if aliased.Alias != "" {
			aliasName := identifier(aliased.Alias)
			name = &aliasName
		}
		val = c.convertExpr(aliased.Expr)
	} else if fn, ok := expr.(*chast.FunctionCall); ok {
		// Handle function calls with alias
		val = c.convertExpr(expr)
		if fn.Alias != "" {
			aliasName := identifier(fn.Alias)
			name = &aliasName
		}
	} else {
		val = c.convertExpr(expr)
	}

	return &ast.ResTarget{
		Name:     name,
		Val:      val,
		Location: int(expr.Pos().Offset),
	}
}

// convertTablesInSelectQuery converts FROM clause
// The new parser represents JOINs as a sequence of table elements where
// subsequent elements have Join information attached
// ARRAY JOIN is also represented as a table element with ArrayJoin field
func (c *cc) convertTablesInSelectQuery(from *chast.TablesInSelectQuery) *ast.List {
	if from == nil || len(from.Tables) == 0 {
		return &ast.List{}
	}

	list := &ast.List{Items: []ast.Node{}}
	var currentJoinBase ast.Node

	for i, elem := range from.Tables {
		if elem == nil {
			continue
		}

		// Handle ARRAY JOIN element (appears as separate table element in new parser)
		if elem.ArrayJoin != nil {
			// Convert ARRAY JOIN to RangeSubselect
			arrayJoinNode := c.convertArrayJoinClauseNew(elem.ArrayJoin)
			if arrayJoinNode != nil {
				list.Items = append(list.Items, arrayJoinNode)
			}
			continue
		}

		if i == 0 {
			// First table - just convert the table expression
			if elem.Table != nil {
				currentJoinBase = c.convertTableExpression(elem.Table)
			}
		} else {
			// Subsequent tables - check for JOIN
			if elem.Table != nil {
				rightTable := c.convertTableExpression(elem.Table)

				if elem.Join != nil {
					// Create a JoinExpr with the accumulated result as Larg
					joinExpr := &ast.JoinExpr{
						Larg:     currentJoinBase,
						Rarg:     rightTable,
						Jointype: c.mapJoinType(elem.Join.Type),
					}

					// Handle ON clause
					if elem.Join.On != nil {
						joinExpr.Quals = c.convertExpr(elem.Join.On)
					}

					// Handle USING clause
					if len(elem.Join.Using) > 0 {
						usingList := &ast.List{Items: []ast.Node{}}
						for _, col := range elem.Join.Using {
							usingList.Items = append(usingList.Items, c.convertExpr(col))
						}
						joinExpr.UsingClause = usingList
					}

					currentJoinBase = joinExpr
				} else {
					// No join info - this is a cross join / comma join
					if currentJoinBase != nil {
						joinExpr := &ast.JoinExpr{
							Larg:     currentJoinBase,
							Rarg:     rightTable,
							Jointype: ast.JoinTypeFull, // Cross join
						}
						currentJoinBase = joinExpr
					} else {
						currentJoinBase = rightTable
					}
				}
			}
		}
	}

	// Add the join chain (or single table) to the list
	if currentJoinBase != nil {
		list.Items = append(list.Items, currentJoinBase)
	}

	return list
}

// convertTableElement converts a single table element in FROM clause (legacy, kept for compatibility)
func (c *cc) convertTableElement(elem *chast.TablesInSelectQueryElement) ast.Node {
	if elem == nil {
		return nil
	}

	// Handle table expression (the actual table reference)
	if elem.Table != nil {
		tableNode := c.convertTableExpression(elem.Table)

		// If there's a join, wrap it
		if elem.Join != nil {
			return c.convertTableJoin(tableNode, elem.Join)
		}
		return tableNode
	}

	// Handle join without base table (chained joins)
	if elem.Join != nil {
		return c.convertTableJoin(nil, elem.Join)
	}

	return nil
}

// convertTableExpression converts a table expression
func (c *cc) convertTableExpression(te *chast.TableExpression) ast.Node {
	if te == nil {
		return &ast.TODO{}
	}

	var baseNode ast.Node

	switch t := te.Table.(type) {
	case *chast.TableIdentifier:
		baseNode = c.convertTableIdentifierExpr(t)
	case *chast.Subquery:
		baseNode = c.convertSubquery(t)
	case *chast.FunctionCall:
		// Table function like numbers(10)
		baseNode = &ast.RangeFunction{
			Functions: &ast.List{Items: []ast.Node{c.convertFunctionCall(t)}},
		}
	default:
		baseNode = c.convertExpr(te.Table)
	}

	// Apply alias if present
	if te.Alias != "" {
		aliasName := identifier(te.Alias)
		switch n := baseNode.(type) {
		case *ast.RangeVar:
			n.Alias = &ast.Alias{Aliasname: &aliasName}
		case *ast.RangeSubselect:
			n.Alias = &ast.Alias{Aliasname: &aliasName}
		case *ast.RangeFunction:
			n.Alias = &ast.Alias{Aliasname: &aliasName}
		}
	}

	return baseNode
}

// convertTableIdentifierExpr converts a table identifier expression
func (c *cc) convertTableIdentifierExpr(t *chast.TableIdentifier) *ast.RangeVar {
	var schema, table *string

	if t.Database != "" {
		dbName := identifier(t.Database)
		schema = &dbName
	}
	if t.Table != "" {
		tableName := identifier(t.Table)
		table = &tableName
	}

	rangeVar := &ast.RangeVar{
		Schemaname: schema,
		Relname:    table,
		Inh:        true,
		Location:   int(t.Pos().Offset),
	}

	if t.Alias != "" {
		aliasName := identifier(t.Alias)
		rangeVar.Alias = &ast.Alias{Aliasname: &aliasName}
	}

	return rangeVar
}

// convertTableJoin converts a JOIN clause
func (c *cc) convertTableJoin(larg ast.Node, join *chast.TableJoin) ast.Node {
	if join == nil {
		return larg
	}

	joinExpr := &ast.JoinExpr{
		Larg:     larg,
		Jointype: c.mapJoinType(join.Type),
	}

	// Handle ON clause
	if join.On != nil {
		joinExpr.Quals = c.convertExpr(join.On)
	}

	// Handle USING clause
	if len(join.Using) > 0 {
		usingList := &ast.List{Items: []ast.Node{}}
		for _, col := range join.Using {
			usingList.Items = append(usingList.Items, c.convertExpr(col))
		}
		joinExpr.UsingClause = usingList
	}

	return joinExpr
}

// mapJoinType maps ClickHouse join types to sqlc join types
func (c *cc) mapJoinType(jt chast.JoinType) ast.JoinType {
	switch jt {
	case chast.JoinLeft:
		return ast.JoinTypeLeft
	case chast.JoinRight:
		return ast.JoinTypeRight
	case chast.JoinFull:
		return ast.JoinTypeFull
	case chast.JoinCross:
		return ast.JoinTypeFull // Cross join approximation
	default:
		return ast.JoinTypeInner
	}
}

// convertExprList converts a slice of expressions to an ast.List
func (c *cc) convertExprList(exprs []chast.Expression) *ast.List {
	list := &ast.List{Items: []ast.Node{}}
	for _, expr := range exprs {
		if node := c.convertExpr(expr); node != nil {
			list.Items = append(list.Items, node)
		}
	}
	return list
}

// convertOrderByElements converts ORDER BY elements
func (c *cc) convertOrderByElements(elements []*chast.OrderByElement) *ast.List {
	list := &ast.List{Items: []ast.Node{}}
	for _, elem := range elements {
		if elem == nil {
			continue
		}

		sortBy := &ast.SortBy{
			Node:     c.convertExpr(elem.Expression),
			Location: int(elem.Pos().Offset),
		}

		if elem.Descending {
			sortBy.SortbyDir = ast.SortByDirDesc
		} else {
			sortBy.SortbyDir = ast.SortByDirAsc
		}

		list.Items = append(list.Items, sortBy)
	}
	return list
}

// convertWithExprs converts WITH clause (CTEs)
func (c *cc) convertWithExprs(exprs []chast.Expression) *ast.WithClause {
	if len(exprs) == 0 {
		return nil
	}

	ctes := &ast.List{Items: []ast.Node{}}
	for _, expr := range exprs {
		if we, ok := expr.(*chast.WithElement); ok {
			ctes.Items = append(ctes.Items, c.convertWithElement(we))
		}
	}

	if len(ctes.Items) == 0 {
		return nil
	}

	return &ast.WithClause{
		Ctes: ctes,
	}
}

// ============================================================================
// Expression Converters
// ============================================================================

// convertIdentifier converts an identifier
func (c *cc) convertIdentifier(ident *chast.Identifier) ast.Node {
	if ident == nil || len(ident.Parts) == 0 {
		return &ast.TODO{}
	}

	fields := &ast.List{Items: []ast.Node{}}
	for _, part := range ident.Parts {
		partName := identifier(part)
		if partName == "*" {
			fields.Items = append(fields.Items, &ast.A_Star{})
		} else {
			fields.Items = append(fields.Items, &ast.String{Str: partName})
		}
	}

	return &ast.ColumnRef{
		Fields:   fields,
		Location: int(ident.Pos().Offset),
	}
}

// convertLiteral converts a literal value
func (c *cc) convertLiteral(lit *chast.Literal) ast.Node {
	if lit == nil {
		return &ast.A_Const{Val: &ast.Null{}}
	}

	switch lit.Type {
	case chast.LiteralNull:
		return &ast.A_Const{Val: &ast.Null{}, Location: int(lit.Pos().Offset)}

	case chast.LiteralBoolean:
		if b, ok := lit.Value.(bool); ok {
			if b {
				return &ast.A_Const{Val: &ast.String{Str: "true"}, Location: int(lit.Pos().Offset)}
			}
			return &ast.A_Const{Val: &ast.String{Str: "false"}, Location: int(lit.Pos().Offset)}
		}

	case chast.LiteralInteger:
		switch v := lit.Value.(type) {
		case int64:
			return &ast.A_Const{Val: &ast.Integer{Ival: v}, Location: int(lit.Pos().Offset)}
		case float64:
			return &ast.A_Const{Val: &ast.Integer{Ival: int64(v)}, Location: int(lit.Pos().Offset)}
		}

	case chast.LiteralFloat:
		switch v := lit.Value.(type) {
		case float64:
			return &ast.A_Const{Val: &ast.Float{Str: strconv.FormatFloat(v, 'f', -1, 64)}, Location: int(lit.Pos().Offset)}
		case string:
			return &ast.A_Const{Val: &ast.Float{Str: v}, Location: int(lit.Pos().Offset)}
		}

	case chast.LiteralString:
		if s, ok := lit.Value.(string); ok {
			return &ast.A_Const{Val: &ast.String{Str: s}, Location: int(lit.Pos().Offset)}
		}

	case chast.LiteralArray:
		if arr, ok := lit.Value.([]interface{}); ok {
			elements := &ast.List{Items: []ast.Node{}}
			for _, elem := range arr {
				// Recursively convert array elements
				if expr, ok := elem.(chast.Expression); ok {
					elements.Items = append(elements.Items, c.convertExpr(expr))
				}
			}
			return &ast.A_ArrayExpr{Elements: elements, Location: int(lit.Pos().Offset)}
		}

	case chast.LiteralTuple:
		if tup, ok := lit.Value.([]interface{}); ok {
			items := &ast.List{Items: []ast.Node{}}
			for _, elem := range tup {
				if expr, ok := elem.(chast.Expression); ok {
					items.Items = append(items.Items, c.convertExpr(expr))
				}
			}
			return &ast.RowExpr{Args: items, Location: int(lit.Pos().Offset)}
		}
	}

	// Fallback
	return &ast.A_Const{Val: &ast.String{Str: ""}, Location: int(lit.Pos().Offset)}
}

// convertFunctionCall converts a function call
func (c *cc) convertFunctionCall(fn *chast.FunctionCall) ast.Node {
	if fn == nil {
		return &ast.TODO{}
	}

	funcName := identifier(fn.Name)
	funcNameLower := normalizeFunctionName(funcName)

	// Handle sqlc_* functions
	var schema string
	var baseFuncName string
	if strings.HasPrefix(funcNameLower, "sqlc_") {
		schema = "sqlc"
		baseFuncName = strings.TrimPrefix(funcNameLower, "sqlc_")
	} else {
		baseFuncName = funcNameLower
	}

	args := &ast.List{Items: []ast.Node{}}
	for _, arg := range fn.Arguments {
		args.Items = append(args.Items, c.convertExpr(arg))
	}

	funcCall := &ast.FuncCall{
		Func: &ast.FuncName{
			Schema: schema,
			Name:   baseFuncName,
		},
		Funcname: &ast.List{
			Items: []ast.Node{&ast.String{Str: funcNameLower}},
		},
		Args:        args,
		AggDistinct: fn.Distinct,
		Location:    int(fn.Pos().Offset),
	}

	// Handle window function (OVER clause)
	if fn.Over != nil {
		funcCall.Over = c.convertWindowSpec(fn.Over)
	}

	return funcCall
}

// convertWindowSpec converts a window specification
func (c *cc) convertWindowSpec(spec *chast.WindowSpec) *ast.WindowDef {
	if spec == nil {
		return nil
	}

	winDef := &ast.WindowDef{}

	if spec.Name != "" {
		name := spec.Name
		winDef.Name = &name
	}

	if len(spec.PartitionBy) > 0 {
		winDef.PartitionClause = c.convertExprList(spec.PartitionBy)
	}

	if len(spec.OrderBy) > 0 {
		winDef.OrderClause = c.convertOrderByElements(spec.OrderBy)
	}

	return winDef
}

// convertBinaryExpr converts a binary expression
func (c *cc) convertBinaryExpr(expr *chast.BinaryExpr) ast.Node {
	if expr == nil {
		return &ast.TODO{}
	}

	// Handle :: type cast operator
	if expr.Op == "::" {
		var typeName *ast.TypeName
		if ident, ok := expr.Right.(*chast.Identifier); ok && len(ident.Parts) > 0 {
			typeStr := identifier(ident.Parts[0])
			mappedType := mapClickHouseType(typeStr)
			if strings.HasSuffix(mappedType, "[]") {
				mappedType = strings.TrimSuffix(mappedType, "[]")
			}
			typeName = &ast.TypeName{
				Name:  mappedType,
				Names: &ast.List{Items: []ast.Node{NewIdentifier(mappedType)}},
			}
		} else {
			typeName = &ast.TypeName{
				Name:  "text",
				Names: &ast.List{Items: []ast.Node{NewIdentifier("text")}},
			}
		}

		return &ast.TypeCast{
			Arg:      c.convertExpr(expr.Left),
			TypeName: typeName,
			Location: int(expr.Pos().Offset),
		}
	}

	return &ast.A_Expr{
		Kind: ast.A_Expr_Kind(0),
		Name: &ast.List{
			Items: []ast.Node{&ast.String{Str: expr.Op}},
		},
		Lexpr:    c.convertExpr(expr.Left),
		Rexpr:    c.convertExpr(expr.Right),
		Location: int(expr.Pos().Offset),
	}
}

// convertUnaryExpr converts a unary expression
func (c *cc) convertUnaryExpr(unary *chast.UnaryExpr) ast.Node {
	if unary == nil {
		return &ast.TODO{}
	}

	return &ast.A_Expr{
		Kind: ast.A_Expr_Kind(1),
		Name: &ast.List{
			Items: []ast.Node{&ast.String{Str: unary.Op}},
		},
		Rexpr:    c.convertExpr(unary.Operand),
		Location: int(unary.Pos().Offset),
	}
}

// convertCastExpr converts a CAST expression
func (c *cc) convertCastExpr(cast *chast.CastExpr) ast.Node {
	if cast == nil {
		return &ast.TODO{}
	}

	var typeName *ast.TypeName
	if cast.Type != nil {
		typeName = c.convertDataType(cast.Type)
	}

	return &ast.TypeCast{
		Arg:      c.convertExpr(cast.Expr),
		TypeName: typeName,
		Location: int(cast.Pos().Offset),
	}
}

// convertDataType converts a data type
func (c *cc) convertDataType(dt *chast.DataType) *ast.TypeName {
	if dt == nil {
		return &ast.TypeName{Name: "text"}
	}

	mappedType := mapClickHouseType(dt.Name)
	if strings.HasSuffix(mappedType, "[]") {
		mappedType = strings.TrimSuffix(mappedType, "[]")
	}

	return &ast.TypeName{
		Name:  mappedType,
		Names: &ast.List{Items: []ast.Node{NewIdentifier(mappedType)}},
	}
}

// convertCaseExpr converts a CASE expression
func (c *cc) convertCaseExpr(caseExpr *chast.CaseExpr) ast.Node {
	if caseExpr == nil {
		return &ast.TODO{}
	}

	var arg ast.Node
	if caseExpr.Operand != nil {
		arg = c.convertExpr(caseExpr.Operand)
	}

	args := &ast.List{Items: []ast.Node{}}
	for _, when := range caseExpr.Whens {
		if when != nil {
			args.Items = append(args.Items, c.convertExpr(when.Condition))
			args.Items = append(args.Items, c.convertExpr(when.Result))
		}
	}

	var elseExpr ast.Node
	if caseExpr.Else != nil {
		elseExpr = c.convertExpr(caseExpr.Else)
	}

	return &ast.CaseExpr{
		Arg:       arg,
		Args:      args,
		Defresult: elseExpr,
		Location:  int(caseExpr.Pos().Offset),
	}
}

// convertIsNullExpr converts IS NULL / IS NOT NULL expressions
func (c *cc) convertIsNullExpr(expr *chast.IsNullExpr) ast.Node {
	if expr == nil {
		return &ast.TODO{}
	}

	nullTestType := ast.NullTestType(0) // IS_NULL
	if expr.Not {
		nullTestType = ast.NullTestType(1) // IS_NOT_NULL
	}

	return &ast.NullTest{
		Arg:          c.convertExpr(expr.Expr),
		Nulltesttype: nullTestType,
		Location:     int(expr.Pos().Offset),
	}
}

// convertTernaryExpr converts a ternary expression
func (c *cc) convertTernaryExpr(ternary *chast.TernaryExpr) ast.Node {
	if ternary == nil {
		return &ast.TODO{}
	}

	return &ast.CaseExpr{
		Arg: nil,
		Args: &ast.List{
			Items: []ast.Node{
				c.convertExpr(ternary.Condition),
				c.convertExpr(ternary.Then),
			},
		},
		Defresult: c.convertExpr(ternary.Else),
		Location:  int(ternary.Pos().Offset),
	}
}

// convertArrayAccess converts array element access
func (c *cc) convertArrayAccess(access *chast.ArrayAccess) ast.Node {
	if access == nil {
		return &ast.TODO{}
	}

	return &ast.A_Indirection{
		Arg: c.convertExpr(access.Array),
		Indirection: &ast.List{
			Items: []ast.Node{
				&ast.A_Indices{
					IsSlice: false,
					Lidx:    c.convertExpr(access.Index),
				},
			},
		},
	}
}

// convertParameter converts a parameter placeholder
func (c *cc) convertParameter(param *chast.Parameter) ast.Node {
	if param == nil {
		return &ast.TODO{}
	}

	// For named parameters, reuse the same number if we've seen this name before
	var number int
	if param.Name != "" {
		if c.paramNames == nil {
			c.paramNames = make(map[string]int)
		}
		if existing, ok := c.paramNames[param.Name]; ok {
			number = existing
		} else {
			c.paramCount++
			number = c.paramCount
			c.paramNames[param.Name] = number
		}
	} else {
		// Unnamed parameter - just increment
		c.paramCount++
		number = c.paramCount
	}

	return &ast.ParamRef{
		Number:   number,
		Location: int(param.Pos().Offset),
		Dollar:   false,
	}
}

// convertSubquery converts a subquery
func (c *cc) convertSubquery(sq *chast.Subquery) ast.Node {
	if sq == nil || sq.Query == nil {
		return &ast.TODO{}
	}

	subquery := c.convert(sq.Query)

	rangeSubselect := &ast.RangeSubselect{
		Subquery: subquery,
	}

	if sq.Alias != "" {
		aliasName := identifier(sq.Alias)
		rangeSubselect.Alias = &ast.Alias{Aliasname: &aliasName}
	} else {
		c.subqueryCount++
		syntheticAlias := "sq_" + strconv.Itoa(c.subqueryCount)
		rangeSubselect.Alias = &ast.Alias{Aliasname: &syntheticAlias}
	}

	return rangeSubselect
}

// convertAsterisk converts a * or table.*
func (c *cc) convertAsterisk(star *chast.Asterisk) ast.Node {
	if star == nil {
		return &ast.TODO{}
	}

	fields := &ast.List{Items: []ast.Node{}}

	if star.Table != "" {
		fields.Items = append(fields.Items, &ast.String{Str: identifier(star.Table)})
	}
	fields.Items = append(fields.Items, &ast.A_Star{})

	return &ast.ColumnRef{
		Fields:   fields,
		Location: int(star.Pos().Offset),
	}
}

// convertTableIdentifier converts a table identifier (used in expressions)
func (c *cc) convertTableIdentifier(ti *chast.TableIdentifier) ast.Node {
	return c.convertTableIdentifierExpr(ti)
}

// convertAliasedExpr converts an aliased expression
func (c *cc) convertAliasedExpr(ae *chast.AliasedExpr) ast.Node {
	if ae == nil {
		return &ast.TODO{}
	}
	return c.convertExpr(ae.Expr)
}

// convertBetweenExpr converts a BETWEEN expression
func (c *cc) convertBetweenExpr(be *chast.BetweenExpr) ast.Node {
	if be == nil {
		return &ast.TODO{}
	}

	opName := "BETWEEN"
	if be.Not {
		opName = "NOT BETWEEN"
	}

	return &ast.A_Expr{
		Kind:  ast.A_Expr_Kind(0),
		Name:  &ast.List{Items: []ast.Node{&ast.String{Str: opName}}},
		Lexpr: c.convertExpr(be.Expr),
		Rexpr: &ast.List{
			Items: []ast.Node{
				c.convertExpr(be.Low),
				c.convertExpr(be.High),
			},
		},
		Location: int(be.Pos().Offset),
	}
}

// convertInExpr converts an IN expression
func (c *cc) convertInExpr(ie *chast.InExpr) ast.Node {
	if ie == nil {
		return &ast.TODO{}
	}

	opName := "IN"
	if ie.Not {
		opName = "NOT IN"
	}

	var rexpr ast.Node
	if ie.Query != nil {
		rexpr = c.convert(ie.Query)
	} else if len(ie.List) > 0 {
		list := &ast.List{Items: []ast.Node{}}
		for _, item := range ie.List {
			list.Items = append(list.Items, c.convertExpr(item))
		}
		rexpr = list
	}

	return &ast.A_Expr{
		Kind:     ast.A_Expr_Kind(0),
		Name:     &ast.List{Items: []ast.Node{&ast.String{Str: opName}}},
		Lexpr:    c.convertExpr(ie.Expr),
		Rexpr:    rexpr,
		Location: int(ie.Pos().Offset),
	}
}

// convertLikeExpr converts a LIKE/ILIKE expression
func (c *cc) convertLikeExpr(le *chast.LikeExpr) ast.Node {
	if le == nil {
		return &ast.TODO{}
	}

	opName := "LIKE"
	if le.CaseInsensitive {
		opName = "ILIKE"
	}
	if le.Not {
		opName = "NOT " + opName
	}

	return &ast.A_Expr{
		Kind:     ast.A_Expr_Kind(0),
		Name:     &ast.List{Items: []ast.Node{&ast.String{Str: opName}}},
		Lexpr:    c.convertExpr(le.Expr),
		Rexpr:    c.convertExpr(le.Pattern),
		Location: int(le.Pos().Offset),
	}
}

// convertIntervalExpr converts an INTERVAL expression
func (c *cc) convertIntervalExpr(ie *chast.IntervalExpr) ast.Node {
	if ie == nil {
		return &ast.TODO{}
	}

	return &ast.TypeCast{
		Arg: c.convertExpr(ie.Value),
		TypeName: &ast.TypeName{
			Name: "interval",
		},
		Location: int(ie.Pos().Offset),
	}
}

// convertExtractExpr converts an EXTRACT expression
func (c *cc) convertExtractExpr(ee *chast.ExtractExpr) ast.Node {
	if ee == nil {
		return &ast.TODO{}
	}

	return &ast.FuncCall{
		Func: &ast.FuncName{Name: "date_part"},
		Args: &ast.List{
			Items: []ast.Node{
				&ast.A_Const{Val: &ast.String{Str: strings.ToLower(ee.Field)}},
				c.convertExpr(ee.From),
			},
		},
		Location: int(ee.Pos().Offset),
	}
}

// convertLambda converts a lambda expression
func (c *cc) convertLambda(lambda *chast.Lambda) ast.Node {
	if lambda == nil {
		return &ast.TODO{}
	}
	// Lambda expressions are ClickHouse-specific; return the body expression
	return c.convertExpr(lambda.Body)
}

// convertWithElement converts a WITH element (CTE)
func (c *cc) convertWithElement(we *chast.WithElement) ast.Node {
	if we == nil {
		return &ast.TODO{}
	}

	cteName := identifier(we.Name)

	var cteQuery ast.Node
	if subq, ok := we.Query.(*chast.Subquery); ok {
		cteQuery = c.convert(subq.Query)
	} else {
		cteQuery = c.convertExpr(we.Query)
	}

	return &ast.CommonTableExpr{
		Ctename:  &cteName,
		Ctequery: cteQuery,
	}
}

// convertColumnsMatcher converts COLUMNS(...) expression
func (c *cc) convertColumnsMatcher(cm *chast.ColumnsMatcher) ast.Node {
	if cm == nil {
		return &ast.TODO{}
	}

	// COLUMNS matcher is ClickHouse-specific; approximate with *
	return &ast.ColumnRef{
		Fields: &ast.List{Items: []ast.Node{&ast.A_Star{}}},
	}
}

// ============================================================================
// Statement Converters
// ============================================================================

// convertInsertQuery converts an INSERT statement
func (c *cc) convertInsertQuery(stmt *chast.InsertQuery) ast.Node {
	if stmt == nil {
		return &ast.TODO{}
	}

	var schema, table *string
	if stmt.Database != "" {
		dbName := identifier(stmt.Database)
		schema = &dbName
	}
	if stmt.Table != "" {
		tableName := identifier(stmt.Table)
		table = &tableName
	}

	insert := &ast.InsertStmt{
		Relation: &ast.RangeVar{
			Schemaname: schema,
			Relname:    table,
		},
		Cols:          c.convertInsertColumns(stmt.Columns),
		ReturningList: &ast.List{},
	}

	// Handle VALUES
	if len(stmt.Values) > 0 {
		insert.SelectStmt = &ast.SelectStmt{
			FromClause:  &ast.List{},
			TargetList:  &ast.List{},
			ValuesLists: c.convertInsertValues(stmt.Values),
		}
	}

	// Handle INSERT ... SELECT
	if stmt.Select != nil {
		insert.SelectStmt = c.convert(stmt.Select)
	}

	return insert
}

// convertInsertColumns converts INSERT column list
func (c *cc) convertInsertColumns(cols []*chast.Identifier) *ast.List {
	list := &ast.List{Items: []ast.Node{}}
	for _, col := range cols {
		if col != nil && len(col.Parts) > 0 {
			colName := identifier(col.Parts[len(col.Parts)-1])
			list.Items = append(list.Items, &ast.ResTarget{
				Name: &colName,
				Val: &ast.ColumnRef{
					Fields: &ast.List{Items: []ast.Node{&ast.String{Str: colName}}},
				},
			})
		}
	}
	return list
}

// convertInsertValues converts INSERT VALUES
func (c *cc) convertInsertValues(values [][]chast.Expression) *ast.List {
	list := &ast.List{Items: []ast.Node{}}
	for _, row := range values {
		inner := &ast.List{Items: []ast.Node{}}
		for _, val := range row {
			inner.Items = append(inner.Items, c.convertExpr(val))
		}
		list.Items = append(list.Items, inner)
	}
	return list
}

// convertCreateQuery converts CREATE statements
func (c *cc) convertCreateQuery(stmt *chast.CreateQuery) ast.Node {
	if stmt == nil {
		return &ast.TODO{}
	}

	// Handle CREATE DATABASE
	if stmt.CreateDatabase {
		var schemaName string
		if stmt.Database != "" {
			schemaName = identifier(stmt.Database)
		}
		return &ast.CreateSchemaStmt{
			Name:        &schemaName,
			IfNotExists: stmt.IfNotExists,
		}
	}

	// Handle CREATE TABLE
	if stmt.Table != "" {
		tableName := &ast.TableName{}
		if stmt.Database != "" {
			tableName.Schema = identifier(stmt.Database)
		}
		tableName.Name = identifier(stmt.Table)

		createStmt := &ast.CreateTableStmt{
			Name:        tableName,
			IfNotExists: stmt.IfNotExists,
		}

		// Convert columns
		if len(stmt.Columns) > 0 {
			cols := []*ast.ColumnDef{}
			for _, col := range stmt.Columns {
				if colDef := c.convertColumnDeclaration(col); colDef != nil {
					cols = append(cols, colDef)
				}
			}
			createStmt.Cols = cols
		}

		return createStmt
	}

	// Handle CREATE VIEW / MATERIALIZED VIEW
	if stmt.View != "" {
		viewName := &ast.TableName{}
		if stmt.Database != "" {
			viewName.Schema = identifier(stmt.Database)
		}
		viewName.Name = identifier(stmt.View)

		// For materialized views, treat them like tables for schema purposes
		if stmt.Materialized {
			createStmt := &ast.CreateTableStmt{
				Name:        viewName,
				IfNotExists: stmt.IfNotExists,
			}

			// Use explicit columns if provided
			if len(stmt.Columns) > 0 {
				cols := []*ast.ColumnDef{}
				for _, col := range stmt.Columns {
					if colDef := c.convertColumnDeclaration(col); colDef != nil {
						cols = append(cols, colDef)
					}
				}
				createStmt.Cols = cols
			}

			return createStmt
		}

		// Regular views - not yet supported
		return &ast.TODO{}
	}

	return &ast.TODO{}
}

// convertColumnDeclaration converts a column declaration
func (c *cc) convertColumnDeclaration(col *chast.ColumnDeclaration) *ast.ColumnDef {
	if col == nil {
		return nil
	}

	var typeName *ast.TypeName
	if col.Type != nil {
		typeName = c.convertDataType(col.Type)
	}

	// Determine nullability
	isNotNull := true
	if col.Nullable != nil && *col.Nullable {
		isNotNull = false
	}

	return &ast.ColumnDef{
		Colname:   identifier(col.Name),
		TypeName:  typeName,
		IsNotNull: isNotNull,
	}
}

// convertAlterQuery converts ALTER statements
func (c *cc) convertAlterQuery(stmt *chast.AlterQuery) ast.Node {
	return &ast.TODO{}
}

// convertDropQuery converts DROP statements
func (c *cc) convertDropQuery(stmt *chast.DropQuery) ast.Node {
	return &ast.TODO{}
}

// convertTruncateQuery converts TRUNCATE statements
func (c *cc) convertTruncateQuery(stmt *chast.TruncateQuery) ast.Node {
	return &ast.TODO{}
}

// convertOptimizeQuery converts OPTIMIZE statements
func (c *cc) convertOptimizeQuery(stmt *chast.OptimizeQuery) ast.Node {
	return &ast.TODO{}
}

// convertDescribeQuery converts DESCRIBE statements
func (c *cc) convertDescribeQuery(stmt *chast.DescribeQuery) ast.Node {
	return &ast.TODO{}
}

// convertExplainQuery converts EXPLAIN statements
func (c *cc) convertExplainQuery(stmt *chast.ExplainQuery) ast.Node {
	return &ast.TODO{}
}

// convertShowQuery converts SHOW statements
func (c *cc) convertShowQuery(stmt *chast.ShowQuery) ast.Node {
	return &ast.TODO{}
}

// mergeArrayJoinIntoFrom integrates ARRAY JOIN into the FROM clause as a special join
// ClickHouse's ARRAY JOIN is unique - it "unfolds" arrays into rows
// We represent it as a cross join with special handling
func (c *cc) mergeArrayJoinIntoFrom(fromClause *ast.List, arrayJoin *chast.ArrayJoinClause) *ast.List {
	if fromClause == nil {
		fromClause = &ast.List{Items: []ast.Node{}}
	}

	// Convert the ARRAY JOIN expression to a join node
	arrayJoinNode := c.convertArrayJoinClauseNew(arrayJoin)

	// Add the ARRAY JOIN to the FROM clause
	if arrayJoinNode != nil {
		fromClause.Items = append(fromClause.Items, arrayJoinNode)
	}

	return fromClause
}

// convertArrayJoinClauseNew converts ClickHouse ARRAY JOIN to sqlc AST
// ARRAY JOIN unfolds arrays into rows - we represent it as a RangeSubselect (derived table)
// This creates a synthetic SELECT that the compiler can understand without special handling
func (c *cc) convertArrayJoinClauseNew(arrayJoin *chast.ArrayJoinClause) ast.Node {
	if arrayJoin == nil || len(arrayJoin.Columns) == 0 {
		return nil
	}

	// Extract column names from the ARRAY JOIN columns
	var colnames []ast.Node
	for _, col := range arrayJoin.Columns {
		colname := c.extractArrayJoinColnameNew(col)
		if colname != nil {
			colnames = append(colnames, colname)
		}
	}

	if len(colnames) == 0 {
		return nil
	}

	return c.createArrayJoinSubquery(colnames)
}

// extractArrayJoinColnameNew extracts the column name from an ARRAY JOIN expression
// Returns a String AST node representing the column name
func (c *cc) extractArrayJoinColnameNew(expr chast.Expression) ast.Node {
	if expr == nil {
		return nil
	}

	// Handle Identifier with Alias (new parser structure)
	if ident, ok := expr.(*chast.Identifier); ok {
		if ident.Alias != "" {
			return &ast.String{Str: identifier(ident.Alias)}
		}
		if len(ident.Parts) > 0 {
			lastName := ident.Parts[len(ident.Parts)-1]
			return &ast.String{Str: identifier(lastName)}
		}
	}

	// Handle aliased expressions (fallback)
	if aliased, ok := expr.(*chast.AliasedExpr); ok {
		if aliased.Alias != "" {
			return &ast.String{Str: identifier(aliased.Alias)}
		}
		return c.extractNameFromExprNew(aliased.Expr)
	}

	return c.extractNameFromExprNew(expr)
}

// extractNameFromExprNew extracts a name from an arbitrary expression
func (c *cc) extractNameFromExprNew(expr chast.Expression) ast.Node {
	if expr == nil {
		return nil
	}

	// Identifier with parts (e.g., u.tags)
	if ident, ok := expr.(*chast.Identifier); ok {
		if ident.Alias != "" {
			return &ast.String{Str: identifier(ident.Alias)}
		}
		if len(ident.Parts) > 0 {
			lastName := ident.Parts[len(ident.Parts)-1]
			return &ast.String{Str: identifier(lastName)}
		}
	}

	return nil
}

// createArrayJoinSubquery creates a synthetic RangeSubselect representing ARRAY JOIN output
// We create a synthetic SelectStmt with ResTargets that have the column names
// The compiler will evaluate this SelectStmt normally via outputColumns logic
func (c *cc) createArrayJoinSubquery(colnames []ast.Node) ast.Node {
	// Filter out any nil column names
	validColnames := []ast.Node{}
	for _, colname := range colnames {
		if colname != nil {
			validColnames = append(validColnames, colname)
		}
	}

	if len(validColnames) == 0 {
		return nil
	}

	// Create a synthetic SELECT statement with the column names
	// SELECT colname1, colname2, ...
	// This allows the compiler's existing outputColumns logic to extract the columns
	targetList := &ast.List{Items: []ast.Node{}}
	for _, colname := range validColnames {
		if strNode, ok := colname.(*ast.String); ok {
			// Create a ResTarget for each column name
			// Use A_Const with a String value - this doesn't require table lookups
			colName := strNode.Str
			targetList.Items = append(targetList.Items, &ast.ResTarget{
				Name: &colName,
				Val: &ast.A_Const{
					Val: &ast.String{Str: colName},
				},
			})
		}
	}

	// Create synthetic SelectStmt for this ARRAY JOIN
	// Initialize with empty Lists to avoid nil pointer dereferences
	syntheticSelect := &ast.SelectStmt{
		TargetList:   targetList,
		FromClause:   &ast.List{},
		GroupClause:  &ast.List{},
		WindowClause: &ast.List{},
		SortClause:   &ast.List{},
	}

	// Wrap in RangeSubselect (derived table)
	// The compiler will call outputColumns on this subquery to get the columns
	return &ast.RangeSubselect{
		Lateral:  false, // ARRAY JOIN is not a lateral subquery
		Subquery: syntheticSelect,
		Alias:    nil, // No need for Colnames since we have a proper Subquery
	}
}

// mapClickHouseType maps ClickHouse types to PostgreSQL-compatible types
func mapClickHouseType(chType string) string {
	// Normalize type name to lowercase for comparison
	typeLower := strings.ToLower(strings.TrimSpace(chType))

	// Handle Nullable wrapper
	if strings.HasPrefix(typeLower, "nullable(") && strings.HasSuffix(typeLower, ")") {
		inner := chType[9 : len(chType)-1]
		return mapClickHouseType(inner)
	}

	// Handle LowCardinality wrapper
	if strings.HasPrefix(typeLower, "lowcardinality(") && strings.HasSuffix(typeLower, ")") {
		inner := chType[15 : len(chType)-1]
		return mapClickHouseType(inner)
	}

	// Handle Array types
	if strings.HasPrefix(typeLower, "array(") && strings.HasSuffix(typeLower, ")") {
		inner := chType[6 : len(chType)-1]
		return mapClickHouseType(inner) + "[]"
	}

	// Map common ClickHouse types to PostgreSQL types
	switch typeLower {
	// Integer types
	case "int8", "tinyint":
		return "smallint"
	case "int16", "smallint":
		return "smallint"
	case "int32", "int", "integer":
		return "integer"
	case "int64", "bigint":
		return "bigint"
	case "int128", "int256":
		return "numeric"
	case "uint8":
		return "smallint"
	case "uint16":
		return "integer"
	case "uint32":
		return "bigint"
	case "uint64", "uint128", "uint256":
		return "numeric"

	// Float types
	case "float32", "float":
		return "real"
	case "float64", "double":
		return "double precision"

	// Decimal types
	case "decimal", "decimal32", "decimal64", "decimal128", "decimal256":
		return "numeric"

	// String types
	case "string", "fixedstring":
		return "text"

	// Date/Time types
	case "date", "date32":
		return "date"
	case "datetime", "datetime64":
		return "timestamp"

	// Boolean
	case "bool", "boolean":
		return "boolean"

	// UUID
	case "uuid":
		return "uuid"

	// JSON
	case "json", "object":
		return "jsonb"

	// IP addresses
	case "ipv4", "ipv6":
		return "inet"

	// Geo types
	case "point":
		return "point"

	// Enum types (map to text)
	case "enum8", "enum16":
		return "text"

	default:
		// Handle parameterized types like Decimal(10,2), FixedString(32), etc.
		if strings.HasPrefix(typeLower, "decimal") ||
			strings.HasPrefix(typeLower, "fixedstring") ||
			strings.HasPrefix(typeLower, "enum8") ||
			strings.HasPrefix(typeLower, "enum16") ||
			strings.HasPrefix(typeLower, "datetime64") {
			// Extract base type
			if strings.HasPrefix(typeLower, "decimal") {
				return "numeric"
			}
			if strings.HasPrefix(typeLower, "fixedstring") {
				return "text"
			}
			if strings.HasPrefix(typeLower, "enum") {
				return "text"
			}
			if strings.HasPrefix(typeLower, "datetime64") {
				return "timestamp"
			}
		}

		// Default: return as-is for unknown types
		return chType
	}
}

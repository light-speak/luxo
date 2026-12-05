// Package querysuite defines the identities shared by query runs and reports.
package querysuite

func Names(graphql bool) []string {
	names := []string{"gin-gorm", "ent-gin", "luxo-binary"}
	if graphql {
		names = append(names, "gqlgen-pg")
	}
	return names
}
func Order(round int, graphql bool) []string {
	names := Names(graphql)
	order := make([]string, len(names))
	for i := range order {
		order[i] = names[(round+i)%len(names)]
	}
	return order
}
func Balanced(rounds int, graphql bool) bool {
	n := len(Names(graphql))
	return rounds >= n && rounds <= 20 && rounds%n == 0
}
func Files(graphql bool) []string {
	files := []string{"query-client", "seed.sql"}
	for _, name := range Names(graphql) {
		files = append(files, name, name+"-h1-cases.json", name+"-h2-cases.json")
	}
	return files
}

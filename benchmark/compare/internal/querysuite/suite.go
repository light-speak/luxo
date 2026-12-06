// Package querysuite defines the identities shared by query runs and reports.
package querysuite

type Suite struct {
	GraphQL, Connect bool
	ConnectCodecs    bool
}

func (s Suite) Names() []string {
	if s.ConnectCodecs {
		return []string{"connect-pg", "connect-json-pg"}
	}
	names := []string{"gin-gorm", "ent-gin", "luxo-binary"}
	if s.GraphQL {
		names = append(names, "gqlgen-pg")
	}
	if s.Connect {
		names = append(names, "connect-pg")
	}
	return names
}
func (s Suite) Order(round int) []string {
	names := s.Names()
	order := make([]string, len(names))
	for i := range order {
		order[i] = names[(round+i)%len(names)]
	}
	return order
}
func (s Suite) Balanced(rounds int) bool {
	if s.ConnectCodecs && (s.GraphQL || s.Connect) {
		return false
	}
	n := len(s.Names())
	return rounds >= n && rounds <= 20 && rounds%n == 0
}
func (s Suite) Files() []string {
	files := []string{"query-client", "seed.sql"}
	if s.ConnectCodecs {
		files = append(files, "same-sql.json")
	}
	for _, name := range s.Names() {
		if name == ServerBinary(name) {
			files = append(files, name)
		}
		files = append(files, name+"-h1-cases.json", name+"-h2-cases.json")
	}
	return files
}

func ServerBinary(name string) string {
	if name == "connect-json-pg" {
		return "connect-pg"
	}
	return name
}

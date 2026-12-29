package expectations

func Greeting(name string) string {
	return `{"data":"Hello, ` + name + `"}`
}

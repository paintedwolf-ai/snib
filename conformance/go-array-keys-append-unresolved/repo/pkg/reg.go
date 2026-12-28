package pkg

type Entry struct{ ID string }

var Registry = []Entry{{ID: "a"}}

func init() {
	Registry = append(Registry, Entry{ID: "b"})
}

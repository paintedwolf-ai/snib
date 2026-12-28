package pkg

type Tab string

const (
	TabGeneral Tab = "general"
	TabEditor  Tab = "editor"
)

type Entry struct{ ID Tab }

var Menu = []Entry{
	{ID: TabGeneral},
	{ID: TabEditor},
	{ID: "extra"},
}

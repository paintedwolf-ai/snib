package pkg

type Action string

const (
	ActionOpen  Action = "open"
	ActionClose Action = "close"
)

var Handlers = map[Action]int{
	ActionOpen: 1,
}

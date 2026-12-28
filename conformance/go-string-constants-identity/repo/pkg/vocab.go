package pkg

type Trigger string

const (
	TriggerMessage Trigger = "message"
	TriggerTimer   Trigger = "timer"
)

type Entry struct{ ID Trigger }

var Registry = []Entry{
	{ID: TriggerMessage},
}

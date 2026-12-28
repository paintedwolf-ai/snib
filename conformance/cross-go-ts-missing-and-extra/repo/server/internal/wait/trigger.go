package wait

type Trigger string

const (
	TriggerMessage Trigger = "message"
	TriggerTimer   Trigger = "timer"
	TriggerDone    Trigger = "done"
)

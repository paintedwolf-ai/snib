package pkg

type Trigger string

const TriggerA Trigger = "a"

var Map = map[Trigger]int{
	TriggerA: 1,
}

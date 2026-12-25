package service

import (
	"strings"
	"sync"
	"testing"
)

// The client may disconnect while an import is still sending. That must never stop the service.
func TestSendWhileSessionCloses(t *testing.T) {
	for i := 0; i < 300; i++ {
		session := CreateSession("race")
		var wg sync.WaitGroup
		for w := 0; w < 5; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for n := 0; n < 50; n++ {
					SendProgress("race", 50, "working")
				}
			}()
		}
		session.Close()
		session.Close()
		wg.Wait()
	}
}

func TestLastMessagesAreDelivered(t *testing.T) {
	session := CreateSession("last")
	SendLog("last", "one", "info")
	SendComplete("last")

	var all []string
	for {
		msg, ok := session.Next(nil)
		if !ok {
			break
		}
		all = append(all, msg)
	}
	if len(all) != 3 || !strings.Contains(all[1], `"progress":100`) || !strings.Contains(all[2], "finished successfully") {
		t.Errorf("messages: %v", all)
	}
	if _, exists := GetSession("last"); exists {
		t.Error("session is still there")
	}
}

func TestOldConnectionKeepsNewSession(t *testing.T) {
	old := CreateSession("same")
	current := CreateSession("same")
	if _, ok := old.Next(nil); ok {
		t.Error("the old session has to end")
	}
	old.Close()
	if s, _ := GetSession("same"); s != current {
		t.Error("closing the old session removed the new one")
	}
	current.Close()
}

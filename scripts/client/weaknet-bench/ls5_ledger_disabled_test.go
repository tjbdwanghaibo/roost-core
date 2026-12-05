//go:build !linux || !single_room_study || !repair_measure || !rolling_history || !lockstep_history5 || repair_oracle

package main

import (
	"testing"
	"time"
)

func TestLS5AbsentOutsideStudyBuild(t *testing.T) {
	if ls5LedgerEnabled || newLS5Authority(time.Now()) != nil || newLS5Consumer(time.Now()) != nil {
		t.Fatal("enabled the ledger in another build")
	}
	s := lockstepTestScenario(t, 0)
	lockstepTestTick(t, s)
	o, err := newLockstepObserver(1)
	if err != nil {
		t.Fatal(err)
	}
	client := benchClient{player: 1, observe: o}
	if _, ok := s.Details()["lockstep_ledger"]; ok || reportFields(t, client.result(options{Players: 1}))["lockstep_ledger"] != nil {
		t.Fatal("legacy server/client report gained LS5 data")
	}
}

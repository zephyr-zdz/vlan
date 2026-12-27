package main

import "testing"

func TestBudgetDarwinACL(t *testing.T) {
	record := make([]uint32, 20)
	record[3] = 0x012cc16d
	record[0], record[1], record[2], record[12], record[18] = 80, 8, 68, 1, 2
	if !denyOnly(record) || denyOnly(record[:19]) {
		t.Fatal("deny or truncated ACL")
	}
	record[18] = 1
	if denyOnly(record) {
		t.Fatal("accepted grant")
	}
}

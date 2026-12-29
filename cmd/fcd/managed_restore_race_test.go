//go:build race

package main

import "time"

// Scheduled restores validate the backup source before listening. Allow for
// race instrumentation on that extra pass through the restored database.
const managedRestoreStartupBudget = 15 * time.Second

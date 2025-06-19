/*
AWSM - AWS Manager
Copyright 2024 Alessandro Gallo

Licensed under the Apache License, Version 2.0.
See LICENSE file for full terms.
*/

package main

import (
	"awsm/cmd"
	"awsm/internal/config"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	config.InitConfig()
	cmd.SetVersionInfo(version, commit, date)
	cmd.Execute()
}

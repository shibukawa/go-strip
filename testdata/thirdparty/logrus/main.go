package main

import (
	"os"

	"github.com/sirupsen/logrus"
)

func main() {
	l := logrus.New()
	l.Out = os.Stdout
	l.Formatter = &logrus.TextFormatter{DisableTimestamp: true}
	l.WithField("k", 1).Info("hello")
}

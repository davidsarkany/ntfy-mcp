package ntfy

import "regexp"

// TopicPattern is the syntax of topic names (and of the sequence IDs this project accepts).
const TopicPattern = `^[-_A-Za-z0-9]{1,64}$`

var topicRegexp = regexp.MustCompile(TopicPattern)

// ValidTopic reports whether name is a valid topic name: 1-64 letters, digits, '-' or '_'.
func ValidTopic(name string) bool {
	return topicRegexp.MatchString(name)
}

package database

func (s *Store) decryptSecretForWrite(value string) (string, error) {
	if s.mirror == nil {
		return value, nil
	}
	switch s.mirror.Status() {
	case MirrorDegraded, MirrorReconnecting:
		return s.mirror.DecryptSecretValue(value)
	default:
		return value, nil
	}
}

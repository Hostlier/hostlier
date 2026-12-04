package runtime

import "hostlier/internal/model"

// configFileContent resolves only the file's exact namespace-scoped secret reference.
func configFileContent(file model.ConfigFile, member, name string, values map[string]string) (string, error) {
	// Nonsecret contents are already part of the immutable project revision.
	if file.Secret == "" {
		return file.Content, nil
	}
	key := "files/" + name
	// Sidecars cannot inherit primary or sibling file credentials.
	if member != "" {
		key = member + "/" + key
	}
	value, ok := values[key]
	// Missing credentials never turn into an empty configuration file.
	if !ok {
		return "", model.Err("CONFIG_SECRET", "Managed config secret revision unavailable")
	}
	return value, nil
}

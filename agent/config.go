package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

type Config struct {
	HubURL     string
	Key        string
	Name       string
	StatePath  string
	ConfigPath string
	Once       bool
	ShowVer    bool
}

var errHelp = errors.New("flag: help requested")

const usageText = `Usage of vitals-agent:
  -config string
        path to an optional KEY=VALUE config file
  -key string
        enrollment key (AGENT_KEY on the hub)
  -name string
        machine name shown on the dashboard
  -once
        collect and send one report, then exit
  -state string
        path to the credential state file
  -url string
        hub base URL, e.g. https://monitor.example.com
  -version
        print version and exit
`

// loadConfig merges command-line flags, environment variables and an optional
// KEY=VALUE config file. Precedence: flags > environment > config file.
func loadConfig(args []string) (Config, error) {
	var flagURL, flagKey, flagName, flagState, flagConfig string
	var flagOnce, flagVersion bool
	set := map[string]bool{}

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if len(arg) < 2 || arg[0] != '-' {
			break // positional arguments stop flag parsing
		}
		name := arg[1:]
		if strings.HasPrefix(name, "-") {
			name = name[1:]
		}
		if name == "" || name[0] == '-' || name[0] == '=' {
			return Config{}, fmt.Errorf("bad flag syntax: %s", arg)
		}
		value := ""
		hasValue := false
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			value = name[eq+1:]
			name = name[:eq]
			hasValue = true
		}
		if name == "h" || name == "help" {
			_, _ = os.Stdout.WriteString(usageText)
			return Config{}, errHelp
		}
		switch name {
		case "url", "key", "name", "state", "config":
			if !hasValue {
				if i+1 >= len(args) {
					return Config{}, fmt.Errorf("flag needs an argument: -%s", name)
				}
				i++
				value = args[i]
			}
			switch name {
			case "url":
				flagURL = value
			case "key":
				flagKey = value
			case "name":
				flagName = value
			case "state":
				flagState = value
			case "config":
				flagConfig = value
			}
			set[name] = true
		case "once", "version":
			b := true
			if hasValue {
				parsed, err := strconv.ParseBool(value)
				if err != nil {
					return Config{}, fmt.Errorf("invalid boolean value %q for -%s", value, name)
				}
				b = parsed
			}
			if name == "once" {
				flagOnce = b
			} else {
				flagVersion = b
			}
			set[name] = true
		default:
			return Config{}, fmt.Errorf("flag provided but not defined: -%s", name)
		}
	}
	if flagVersion {
		return Config{ShowVer: true}, nil
	}

	configPath := flagConfig
	if configPath == "" {
		configPath = os.Getenv("VITALS_CONFIG")
	}
	fileVals := map[string]string{}
	if configPath == "" {
		for _, candidate := range []string{"/etc/vitals/agent.conf", userConfigPath()} {
			if candidate == "" {
				continue
			}
			if _, err := os.Stat(candidate); err == nil {
				configPath = candidate
				break
			}
		}
	}
	if configPath != "" {
		vals, err := readConfigFile(configPath)
		if err != nil {
			return Config{}, fmt.Errorf("read config %s: %w", configPath, err)
		}
		fileVals = vals
	}

	pick := func(flagName, flagVal, envName string) string {
		if set[flagName] {
			return flagVal
		}
		if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
			return v
		}
		return fileVals[envName]
	}

	cfg := Config{
		HubURL:     strings.TrimSpace(pick("url", flagURL, "VITALS_URL")),
		Key:        strings.TrimSpace(pick("key", flagKey, "VITALS_KEY")),
		Name:       strings.TrimSpace(pick("name", flagName, "VITALS_NAME")),
		StatePath:  strings.TrimSpace(pick("state", flagState, "VITALS_STATE")),
		ConfigPath: configPath,
		Once:       flagOnce,
	}
	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c *Config) validate() error {
	if c.HubURL == "" {
		return errors.New("hub URL is required (--url, VITALS_URL or VITALS_URL= in the config file)")
	}
	if _, _, err := parseEndpoint(c.HubURL, false); err != nil {
		return fmt.Errorf("hub URL %q must start with http:// or https:// and include a host", c.HubURL)
	}
	c.HubURL = strings.TrimRight(c.HubURL, "/")

	if c.Key == "" {
		return errors.New("enrollment key is required (--key, VITALS_KEY or VITALS_KEY= in the config file)")
	}
	if c.Name == "" {
		host, err := os.Hostname()
		if err != nil || strings.TrimSpace(host) == "" {
			return errors.New("machine name is required (--name, VITALS_NAME or VITALS_NAME= in the config file)")
		}
		c.Name = strings.TrimSpace(host)
	}
	if utf8.RuneCountInString(c.Name) > 48 {
		return errors.New("machine name must be 48 characters or fewer")
	}
	if c.StatePath == "" {
		c.StatePath = defaultStatePath()
	}
	return nil
}

func readConfigFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	vals := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
			v = v[1 : len(v)-1]
		}
		vals[k] = v
	}
	return vals, sc.Err()
}

func defaultStatePath() string {
	if os.Geteuid() == 0 {
		return "/var/lib/vitals/agent.json"
	}
	if dir := os.Getenv("XDG_STATE_HOME"); dir != "" {
		return filepath.Join(dir, "vitals", "agent.json")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".local", "state", "vitals", "agent.json")
	}
	return "vitals-agent.state.json"
}

func userConfigPath() string {
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "vitals", "agent.conf")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "vitals", "agent.conf")
	}
	return ""
}

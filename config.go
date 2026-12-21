package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// env is the process configuration, from the environment.
type env struct {
	ConfigHubURL string
	PrivateKey   string
	StaticToken  string
	ConfigFile   string
	UserAgent    string
}

func loadEnv() (env, error) {
	e := env{
		ConfigHubURL: strings.TrimRight(os.Getenv("CONFIGHUB_URL"), "/"),
		PrivateKey:   os.Getenv("CONFIGHUB_AUTH_PRIVATE_KEY"),
		StaticToken:  os.Getenv("CONFIGHUB_TOKEN"),
		ConfigFile:   os.Getenv("CLOUDFACTS_CONFIG_FILE"),
		UserAgent:    "cloudfactsbot/" + version,
	}
	var missing []string
	if e.ConfigHubURL == "" {
		missing = append(missing, "CONFIGHUB_URL")
	}
	if e.ConfigFile == "" {
		missing = append(missing, "CLOUDFACTS_CONFIG_FILE")
	}
	if len(missing) > 0 {
		return env{}, fmt.Errorf("missing required environment: %s", strings.Join(missing, ", "))
	}
	if e.PrivateKey == "" && e.StaticToken == "" {
		return env{}, fmt.Errorf("no ConfigHub credential: set CONFIGHUB_AUTH_PRIVATE_KEY or CONFIGHUB_TOKEN")
	}
	return e, nil
}

// botConfig is the configuration document.
type botConfig struct {
	Defaults struct {
		Space        string        `yaml:"space"`
		PollInterval time.Duration `yaml:"pollInterval"`
	} `yaml:"defaults"`
	Sources []sourceConfig `yaml:"sources"`
}

type sourceConfig struct {
	ID         string     `yaml:"id"`
	Space      string     `yaml:"space"`
	Unit       string     `yaml:"unit"`
	ConfigName string     `yaml:"configName"`
	Include    []string   `yaml:"include"`
	SSM        *ssmConfig `yaml:"ssm"`
}

type ssmConfig struct {
	Region string `yaml:"region"`
	Path   string `yaml:"path"`
}

func loadBotConfig(path string) (botConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return botConfig{}, err
	}
	var c botConfig
	if err := yaml.Unmarshal(data, &c); err != nil {
		return botConfig{}, fmt.Errorf("%s: %w", path, err)
	}
	if c.Defaults.PollInterval == 0 {
		c.Defaults.PollInterval = 5 * time.Minute
	}
	seen := map[string]bool{}
	for i := range c.Sources {
		s := &c.Sources[i]
		if s.ID == "" {
			return botConfig{}, fmt.Errorf("source %d: id is required", i)
		}
		if seen[s.ID] {
			return botConfig{}, fmt.Errorf("source %s: duplicate id", s.ID)
		}
		seen[s.ID] = true
		if s.Space == "" {
			s.Space = c.Defaults.Space
		}
		if s.Space == "" {
			return botConfig{}, fmt.Errorf("source %s: no space (set it or defaults.space)", s.ID)
		}
		if s.Unit == "" {
			s.Unit = s.ID
		}
		if s.ConfigName == "" {
			s.ConfigName = s.ID
		}
		if s.SSM == nil {
			return botConfig{}, fmt.Errorf("source %s: no backend (only ssm is supported)", s.ID)
		}
		if !strings.HasPrefix(s.SSM.Path, "/") || !strings.HasSuffix(s.SSM.Path, "/") {
			return botConfig{}, fmt.Errorf("source %s: ssm.path must start and end with /", s.ID)
		}
	}
	return c, nil
}

package external

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/bridgecrewio/yor/src/codeowners"
	"github.com/bridgecrewio/yor/src/common/logger"
	"github.com/bridgecrewio/yor/src/common/structure"
	"github.com/bridgecrewio/yor/src/common/tagging"
	"github.com/bridgecrewio/yor/src/common/tagging/tags"
	"github.com/bridgecrewio/yor/src/common/utils"
	"github.com/goccy/go-yaml"
)

var EnvVariableRegex = regexp.MustCompile(`\${env:([^\s]+)}`)

type TagGroup struct {
	tagging.TagGroup
	configFilePath  string
	config          *Config
	tagGroupsByName map[string][]Tag
	useCodeOwners   bool
}

type Tag struct {
	tags.ITag
	defaultValue string
	filters      map[string]any
	matches      MatchesConfig
}

type Config struct {
	TagGroups []struct {
		TagGroupName string     `yaml:"name" json:"name"`
		Tags         TagsConfig `yaml:"tags" json:"tags"`
	} `yaml:"tag_groups" json:"tag_groups"`
}

type TagsConfig []struct {
	TagKey   string         `yaml:"name" json:"name"`
	TagValue TagConfigValue `yaml:"value" json:"value"`
	// Filters  TagFilters     `yaml:"filters,omitempty" json:"filters,omitempty"`
	Filters map[string]any `yaml:"filters,omitempty" json:"filters,omitempty"`
}

type TagFilters struct {
	Tags          map[string]any `yaml:"tags,omitempty" json:"tags,omitempty"`
	Directory     string         `yaml:"directory,omitempty" json:"directory,omitempty"`
	Resource_type string         `yaml:"resource_type,omitempty" json:"resource_type,omitempty"`
}

type TagConfigValue struct {
	Default string        `yaml:"default" json:"default"`
	Matches MatchesConfig `yaml:"matches" json:"matches"`
}

type MatchesConfig []map[string]any

func (t Tag) SatisfyFilters(block structure.IBlock) bool {
	newTags, existingTags := block.GetNewTags(), block.GetExistingTags()
	var blockTags = make([]tags.ITag, len(newTags)+len(existingTags))
	copy(blockTags, append(newTags, existingTags...))
	satisfyFilters := true
	for filterKey, filterValue := range t.filters {
		// This means that the filters are ANDed instead of ORed
		if !satisfyFilters {
			break
		}

		switch filterKey {
		case "tags":
			for filterTagKey, filterTagValue := range filterValue.(map[any]any) {
				strFilterValue := filterTagValue
				if val, ok := filterTagValue.(int); ok {
					strFilterValue = strconv.Itoa(val)
				}
				foundFilterTag := false
				for _, blockTag := range blockTags {
					if blockTag.GetKey() == filterTagKey && blockTag.GetValue() == strFilterValue {
						foundFilterTag = true
						break
					}
				}
				satisfyFilters = satisfyFilters && foundFilterTag
			}

		case "directory":
			prefixes := make([]string, 0)

			filterValues := filterValue.([]string)
			prefixes = append(prefixes, filterValues...)

			satisfyFilters = false
			blockFP := block.GetFilePath()
			logger.Debug(fmt.Sprintf("Testing if block in path %v matches filter [%v]", blockFP, strings.Join(prefixes, ", ")))

			for _, p := range prefixes {
				if strings.HasPrefix(blockFP, p) {
					satisfyFilters = true
					break
				}
			}

		case "resource_type":
			allowedResourceTypes := make([]string, 0)

			filterValues := filterValue.([]string)
			allowedResourceTypes = append(allowedResourceTypes, filterValues...)

			resourceType := block.GetResourceType()

			satisfyFilters = slices.Contains(allowedResourceTypes, resourceType)

		}
	}
	return satisfyFilters
}

func (t *TagGroup) InitExternalTagGroups(configFilePath string, useCodeOwners bool) {
	t.configFilePath = configFilePath
	t.useCodeOwners = useCodeOwners
	t.tagGroupsByName = make(map[string][]Tag)
	t.InitExternalTagGroup()

}

func (t *TagGroup) InitTagGroup(dir string, skippedTags []string, explicitlySpecifiedTags []string, _ ...tagging.InitTagGroupOption) {
	t.SkippedTags = skippedTags
	t.SpecifiedTags = explicitlySpecifiedTags
	t.Dir = dir
}

func (t *TagGroup) InitExternalTagGroup() {
	configMap := Config{}
	confBytes, err := os.ReadFile(t.configFilePath)
	if err != nil {
		logger.Error(err.Error())
	}
	errYaml := yaml.Unmarshal(confBytes, &configMap)
	if errYaml != nil {
		logger.Error(errYaml.Error())
	}
	t.config = &configMap
	t.extractExternalTags()
}

func (t *TagGroup) extractExternalTags() {
	tagGroups := t.config.TagGroups
	for _, tagGroup := range tagGroups {
		logger.Info(fmt.Sprintf("extracting tag group named %v from yaml", tagGroup))
		tagGroupTags := tagGroup.Tags
		tagGroupName := evaluateTemplateVariable(tagGroup.TagGroupName)
		t.tagGroupsByName[tagGroupName] = t.ExtractExternalGroupsTags(tagGroupTags)
	}
}

func (t *TagGroup) GetDefaultTags() []tags.ITag {
	return []tags.ITag{}
}

func (t *TagGroup) CreateTagsForBlock(block structure.IBlock) error {
	logger.Info(fmt.Sprintf("external tag group creating tags for block %v", block.GetResourceID()))
	newTags, existingTags := block.GetNewTags(), block.GetExistingTags()
	var filteredNewTags = make([]tags.ITag, len(newTags))
	blockTags := make([]tags.ITag, len(newTags)+len(existingTags))
	copy(filteredNewTags, newTags)
	newTagsNum := 0
	var newTagKeys []string
	for _, groupTags := range t.tagGroupsByName {
		for _, groupTag := range groupTags {
			tagValue, err := t.CalculateTagValue(block, groupTag)
			if err != nil {
				logger.Error(err.Error())
			}
			if tagValue == nil {
				for i, newTag := range newTags {
					if newTag.GetKey() == groupTag.GetKey() {
						filteredNewTags = append(filteredNewTags[:i], filteredNewTags[i+1:]...)
					}
				}
			} else {
				filteredNewTags = append(filteredNewTags, tagValue)
				newTagsNum++
				newTagKeys = append(newTagKeys, groupTag.GetKey())
			}
		}
	}
	if newTagsNum > 0 {
		logger.Info(fmt.Sprintf("Created %d new tags: [%v]", newTagsNum, strings.Join(newTagKeys, ", ")))
		copy(blockTags, append(filteredNewTags, existingTags...))
		t.SetTags(blockTags)
		block.AddNewTags(filteredNewTags)
	}
	return nil
}

func (t *TagGroup) CalculateTagValue(block structure.IBlock, tag Tag) (tags.ITag, error) {
	var retTag = &tags.Tag{}
	if !tag.SatisfyFilters(block) {
		return nil, nil
	}
	retTag.Key = tag.GetKey()
	retTag.Value = evaluateTemplateVariable(tag.defaultValue)
	blockTags := append(block.GetExistingTags(), block.GetNewTags()...)
	gitModifiersCounts := make(map[string]int)
	// Tag matching
	if len(tag.matches) > 0 {
		for _, matchEntry := range tag.matches {
			for matchValue, matchObj := range matchEntry {
				// Currently, we only allow matches on tags
				switch matchType := matchObj.(type) {
				case string:
					retTag.Value = evaluateTemplateVariable(matchType)
				case map[any]any:
					matching := true
					for tagName, tagMatch := range matchType["tags"].(map[any]any) {
						foundTag := false
						switch tagMatchV := tagMatch.(type) {
						case string:
							for _, blockTag := range blockTags {
								blockTagKey, blockTagValue := blockTag.GetKey(), blockTag.GetValue()
								if blockTagKey == tagName && blockTagValue == tagMatchV {
									foundTag = true
									break
								}
							}
						case []string, []any:
							if tagMatchTypeSwitch, ok := tagMatchV.([]any); ok {
								tagMatchStrings := make([]string, len(tagMatchTypeSwitch))
								for i := range tagMatchTypeSwitch {
									tagMatchStrings[i] = tagMatchTypeSwitch[i].(string)
								}

								for _, blockTag := range blockTags {
									blockTagKey, blockTagValue := blockTag.GetKey(), blockTag.GetValue()
									if blockTagKey == tagName {
										if blockTagKey == tags.GitModifiersTagKey {
											for _, val := range strings.Split(blockTagValue, "/") {
												if utils.InSlice(tagMatchStrings, val) {
													gitModifiersCounts[matchValue]++
												}
											}
										} else if utils.InSlice(tagMatchStrings, blockTagValue) {
											foundTag = true
											break
										}
									}
								}
							}
						}
						matching = matching && foundTag
					}
					if matching {
						retTag.Value = evaluateTemplateVariable(matchValue)
						break
					}
				}
			}
		}
		if len(gitModifiersCounts) == 1 {
			for k := range gitModifiersCounts {
				retTag.Value = evaluateTemplateVariable(k)
				break
			}
		} else if t.useCodeOwners && len(gitModifiersCounts) > 1 {
			if res, found := t.getSectionFromCodeOwners(block); found {
				retTag.Value = res
			}
		}
		return retTag, nil
	} else if tag.defaultValue != "" {
		return retTag, nil
	}
	return Tag{}, fmt.Errorf("could not compute external tag %s", tag.GetKey())
}

func (t *TagGroup) getSectionFromCodeOwners(block structure.IBlock) (string, bool) {
	// this function should be safe to use because we will not always have code owners file
	path, err := os.Getwd()
	if err != nil {
		logger.Error(err.Error())
		return "", false
	}
	owners, err := codeowners.NewSingleCodeOwners(path)
	if err != nil {
		logger.Error(err.Error())
		return "", false
	}
	section := owners.Section(block.GetFilePath())
	if len(section) > 0 { // not an empty string
		return section, true
	}
	return "", false
}

func (t *TagGroup) ExtractExternalGroupsTags(tagsConfig TagsConfig) []Tag {
	var groupTags []Tag
	for _, tagConfig := range tagsConfig {
		var groupFilters = tagConfig.Filters
		tagValueObj := tagConfig.TagValue
		tagKey := evaluateTemplateVariable(tagConfig.TagKey)
		computedTag, err := parseExternalTag(tagValueObj, tagKey, groupFilters)
		if err != nil {
			logger.Error(err.Error())
		}
		groupTags = append(groupTags, computedTag)
	}
	return groupTags
}

func evaluateTemplateVariable(val string) string {
	envVariableMatch := EnvVariableRegex.FindStringSubmatch(val)
	if len(envVariableMatch) == 2 {
		envVal, exists := os.LookupEnv(envVariableMatch[1])
		if !exists {
			logger.Warning(fmt.Sprintf("environment variable %s is not found", envVariableMatch[1]))
		} else {
			return envVal
		}
	}
	return val
}

func parseExternalTag(tagValueObj TagConfigValue, tagKey string, groupFilters map[string]any) (Tag, error) {
	var parsedTag = Tag{filters: groupFilters}
	if tagValueObj.Matches == nil && tagValueObj.Default == "" {
		return Tag{}, fmt.Errorf("please specify either a default tag value and/or a computed tag value")
	}
	parsedTag.defaultValue = tagValueObj.Default
	parsedTag.ITag = &tags.Tag{Key: tagKey, Value: tagValueObj.Default}
	parsedTag.matches = tagValueObj.Matches
	return parsedTag, nil
}

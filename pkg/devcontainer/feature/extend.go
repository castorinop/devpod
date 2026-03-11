package feature

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/sirupsen/logrus"
	"github.com/skevetter/devpod/pkg/copy"
	"github.com/skevetter/devpod/pkg/devcontainer/config"
	"github.com/skevetter/devpod/pkg/devcontainer/graph"
	"github.com/skevetter/devpod/pkg/devcontainer/metadata"
	"github.com/skevetter/log"
)

var featureSafeIDRegex1 = regexp.MustCompile(`[^\w_]`)
var featureSafeIDRegex2 = regexp.MustCompile(`^[\d_]+`)

const FEATURE_BASE_DOCKERFILE = `
FROM $_DEV_CONTAINERS_BASE_IMAGE AS dev_containers_target_stage

USER root

COPY ./` + config.DevPodContextFeatureFolder + `/ /tmp/build-features/
RUN chmod -R 0755 /tmp/build-features && ls /tmp/build-features

#{featureLayer}

ARG _DEV_CONTAINERS_IMAGE_USER=root
USER $_DEV_CONTAINERS_IMAGE_USER
`

// =============================================================================
// Layer Optimization Configuration
// =============================================================================

// LayerConfig holds configuration for layer optimization
type LayerConfig struct {
	// EnableLayerOptimization enables the multi-stage build with layer optimization
	EnableLayerOptimization bool
	// HeavyThresholdBytes features larger than this are considered "heavy"
	HeavyThresholdBytes int64
	// HeavyFeatureIDs is a list of known heavy features
	HeavyFeatureIDs []string
	// BaseLayerIDs is a list of feature IDs that should be in base layer
	BaseLayerIDs []string
}

const (
	// EnvLayerOptimization is the environment variable to enable layer optimization
	EnvLayerOptimization = "DEVPOD_LAYER_OPTIMIZATION"
	// EnvHeavyThresholdBytes is the environment variable for heavy threshold in bytes
	EnvHeavyThresholdBytes = "DEVPOD_HEAVY_THRESHOLD_BYTES"
	// EnvHeavyFeatureIDs is the environment variable for comma-separated heavy feature IDs
	EnvHeavyFeatureIDs = "DEVPOD_HEAVY_FEATURE_IDS"
	// EnvBaseLayerIDs is the environment variable for comma-separated base layer feature IDs
	EnvBaseLayerIDs = "DEVPOD_BASE_LAYER_IDS"
)

// DefaultLayerConfig returns default layer configuration (disabled by default)
func DefaultLayerConfig() LayerConfig {
	return LayerConfig{
		HeavyThresholdBytes:     500 * 1024 * 1024, // 500MB
		HeavyFeatureIDs:         []string{},
		BaseLayerIDs:            []string{},
		EnableLayerOptimization: false, // Disabled by default for backward compatibility
	}
}

// GetLayerConfig returns layer configuration from devcontainer.json customizations
// and environment variables. ENV variables take precedence over config.
func GetLayerConfig(devPodConfig *config.DevPodCustomizations) LayerConfig {
	cfg := DefaultLayerConfig()

	// First, load from devcontainer.json config
	if devPodConfig != nil && devPodConfig.LayerOptimization != nil {
		layerOpt := devPodConfig.LayerOptimization
		if layerOpt.Enabled {
			cfg.EnableLayerOptimization = layerOpt.Enabled
		}
		if layerOpt.HeavyThresholdBytes > 0 {
			cfg.HeavyThresholdBytes = layerOpt.HeavyThresholdBytes
		}
		if len(layerOpt.HeavyFeatureIDs) > 0 {
			cfg.HeavyFeatureIDs = layerOpt.HeavyFeatureIDs
		}
		if len(layerOpt.BaseLayerIDs) > 0 {
			cfg.BaseLayerIDs = layerOpt.BaseLayerIDs
		}
	}

	// Then, override with ENV variables (they take precedence)
	if envValue := os.Getenv(EnvLayerOptimization); envValue != "" {
		cfg.EnableLayerOptimization = strings.ToLower(envValue) == "true" || envValue == "1"
	}

	if envValue := os.Getenv(EnvHeavyThresholdBytes); envValue != "" {
		if threshold, err := strconv.ParseInt(envValue, 10, 64); err == nil && threshold > 0 {
			cfg.HeavyThresholdBytes = threshold
		}
	}

	if envValue := os.Getenv(EnvHeavyFeatureIDs); envValue != "" {
		cfg.HeavyFeatureIDs = strings.Split(envValue, ",")
	}

	if envValue := os.Getenv(EnvBaseLayerIDs); envValue != "" {
		cfg.BaseLayerIDs = strings.Split(envValue, ",")
	}

	return cfg
}

type ExtendedBuildInfo struct {
	Features          []*config.FeatureSet
	FeaturesBuildInfo *BuildInfo

	MetadataConfig *config.ImageMetadataConfig
	MetadataLabel  string

	// LayerConfig contains the layer optimization configuration
	LayerConfig LayerConfig
}

type BuildInfo struct {
	FeaturesFolder          string
	DockerfileContent       string
	OverrideTarget          string
	DockerfilePrefixContent string
	BuildArgs               map[string]string
	// BaseImage is the base image for multi-stage feature builds
	BaseImage string
}

func GetExtendedBuildInfo(ctx *config.SubstitutionContext, imageBuildInfo *config.ImageBuildInfo, target string, devContainerConfig *config.SubstitutedConfig, log log.Logger, forceBuild bool) (*ExtendedBuildInfo, error) {
	features, err := fetchFeatures(devContainerConfig.Config, log, forceBuild)
	if err != nil {
		return nil, fmt.Errorf("fetch features: %w", err)
	}

	mergedImageMetadataConfig, err := metadata.GetDevContainerMetadata(ctx, imageBuildInfo.Metadata, devContainerConfig, features)
	if err != nil {
		return nil, fmt.Errorf("get dev container metadata: %w", err)
	}

	marshalled, err := json.Marshal(mergedImageMetadataConfig.Raw)
	if err != nil {
		return nil, err
	}

	// no features?
	if len(features) == 0 {
		return &ExtendedBuildInfo{
			MetadataLabel:  string(marshalled),
			MetadataConfig: mergedImageMetadataConfig,
		}, nil
	}

	contextPath := config.GetContextPath(devContainerConfig.Config)
	effectiveImageBuildInfo := *imageBuildInfo
	effectiveImageBuildInfo.Metadata = mergedImageMetadataConfig

	// Get layer optimization config from devcontainer.json and ENV
	devPodConfig := config.GetDevPodCustomizations(devContainerConfig.Config)
	layerCfg := GetLayerConfig(devPodConfig)

	// Debug log for layer optimization
	if log != nil && layerCfg.EnableLayerOptimization {
		log.WithFields(logrus.Fields{
			"enabled":              layerCfg.EnableLayerOptimization,
			"heavyThresholdBytes":  layerCfg.HeavyThresholdBytes,
			"heavyFeatureIDs":      layerCfg.HeavyFeatureIDs,
			"baseLayerIDs":         layerCfg.BaseLayerIDs,
		}).Debug("Layer optimization enabled")
	}

	// Determine base image for multi-stage features
	baseImage := target // default to target (image from devcontainer.json)
	if imageBuildInfo.Dockerfile != nil && imageBuildInfo.Dockerfile.Raw != "" {
		baseImage = extractFirstFromImageDockerfile(imageBuildInfo.Dockerfile.Raw)
	}

	buildInfo, err := getFeatureBuildOptions(contextPath, &effectiveImageBuildInfo, target, baseImage, features, layerCfg)
	if err != nil {
		return nil, err
	}

	return &ExtendedBuildInfo{
		Features:          features,
		FeaturesBuildInfo: buildInfo,
		MetadataConfig:    mergedImageMetadataConfig,
		MetadataLabel:     string(marshalled),
		LayerConfig:       layerCfg,
	}, nil
}

func getFeatureBuildOptions(contextPath string, imageBuildInfo *config.ImageBuildInfo, target, baseImage string, features []*config.FeatureSet, layerCfg LayerConfig) (*BuildInfo, error) {
	containerUser, remoteUser := findContainerUsers(imageBuildInfo.Metadata, "", imageBuildInfo.User)

	// copy features
	featureFolder := filepath.Join(contextPath, config.DevPodContextFeatureFolder)
	err := copyFeaturesToDestination(features, featureFolder)
	if err != nil {
		return nil, err
	}

	// write devcontainer-features.builtin.env, its important to have a terminating \n here as we append to that file later
	err = os.WriteFile(filepath.Join(featureFolder, "devcontainer-features.builtin.env"), []byte(`_CONTAINER_USER=`+containerUser+`
_REMOTE_USER=`+remoteUser+"\n"), 0600)
	if err != nil {
		return nil, err
	}

	// Build the Dockerfile: single-stage (main) or multi-stage (layer optimization)
	var dockerfileContent string
	if layerCfg.EnableLayerOptimization {
		// Multi-stage build with layer optimization
		dockerfileContent = buildMultiStageDockerfile(containerUser, remoteUser, baseImage, features, featureFolder)
	} else {
		// Single-stage build (main behavior - backward compatible)
		dockerfileContent = strings.ReplaceAll(FEATURE_BASE_DOCKERFILE, "#{featureLayer}", getFeatureLayers(containerUser, remoteUser, features))
	}

	// get build syntax from Dockerfile or use default
	syntax := "docker.io/docker/dockerfile:1.4"
	if imageBuildInfo.Dockerfile != nil && imageBuildInfo.Dockerfile.Syntax != "" {
		syntax = imageBuildInfo.Dockerfile.Syntax
	}
	dockerfilePrefix := fmt.Sprintf(`
# syntax=%s
ARG _DEV_CONTAINERS_BASE_IMAGE=placeholder`, syntax)

	return &BuildInfo{
		FeaturesFolder:          featureFolder,
		DockerfileContent:       dockerfileContent,
		DockerfilePrefixContent: dockerfilePrefix,
		OverrideTarget:          "dev_containers_target_stage",
		BaseImage:               baseImage,
		BuildArgs: map[string]string{
			"_DEV_CONTAINERS_BASE_IMAGE": baseImage,
			"_DEV_CONTAINERS_IMAGE_USER": imageBuildInfo.User,
		},
	}, nil
}

func copyFeaturesToDestination(features []*config.FeatureSet, targetDir string) error {
	// make sure the folder doesn't exist initially
	_ = os.RemoveAll(targetDir)
	for i, feature := range features {
		featureDir := filepath.Join(targetDir, strconv.Itoa(i))
		err := os.MkdirAll(featureDir, 0755)
		if err != nil {
			return err
		}

		err = copy.Directory(feature.Folder, featureDir)
		if err != nil {
			return fmt.Errorf("copy feature %s: %w", feature.ConfigID, err)
		}

		// copy feature folder
		envPath := filepath.Join(featureDir, "devcontainer-features.env")
		variables := getFeatureEnvVariables(feature.Config, feature.Options)
		err = os.WriteFile(envPath, []byte(strings.Join(variables, "\n")), 0600)
		if err != nil {
			return fmt.Errorf("write variables of feature %s: %w", feature.ConfigID, err)
		}

		installWrapperPath := filepath.Join(featureDir, "devcontainer-features-install.sh")
		installWrapperContent := getFeatureInstallWrapperScript(feature.ConfigID, feature.Config, variables)
		err = os.WriteFile(installWrapperPath, []byte(installWrapperContent), 0600)
		if err != nil {
			return fmt.Errorf("write install wrapper script for feature %s: %w", feature.ConfigID, err)
		}
	}

	return nil
}

func getFeatureSafeID(featureID string) string {
	return strings.ToUpper(featureSafeIDRegex2.ReplaceAllString(featureSafeIDRegex1.ReplaceAllString(featureID, "_"), "_"))
}

func getFeatureLayers(containerUser, remoteUser string, features []*config.FeatureSet) string {
	result := `RUN \
echo "_CONTAINER_USER_HOME=$(getent passwd ` + containerUser + ` | cut -d: -f6)" >> /tmp/build-features/devcontainer-features.builtin.env && \
echo "_REMOTE_USER_HOME=$(getent passwd ` + remoteUser + ` | cut -d: -f6)" >> /tmp/build-features/devcontainer-features.builtin.env

`
	for i, feature := range features {
		result += generateContainerEnvs(feature)
		result += `
RUN cd /tmp/build-features/` + strconv.Itoa(i) + ` \
&& chmod +x ./devcontainer-features-install.sh \
&& ./devcontainer-features-install.sh

`
	}

	return result
}

// =============================================================================
// Multi-Stage Build Functions (Layer Optimization)
// =============================================================================

// extractFirstFromImageDockerfile extracts the base image from the first FROM instruction
// in a Dockerfile. For example, "FROM ubuntu:22.04 AS base" returns "ubuntu:22.04".
func extractFirstFromImageDockerfile(dockerfileContent string) string {
	if dockerfileContent == "" {
		return ""
	}

	lines := strings.Split(dockerfileContent, "\n")
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "FROM ") {
			// Extract the image part, removing any AS stage name
			parts := strings.Fields(trimmed[5:]) // Skip "FROM "
			if len(parts) > 0 {
				image := parts[0]
				// Remove any AS stage name if present
				for i, part := range parts {
					if strings.ToLower(part) == "as" && i+1 < len(parts) {
						// This is an AS clause, image is before it
						break
					}
				}
				return image
			}
		}
	}
	return ""
}

// buildMultiStageDockerfile generates a multi-stage Dockerfile where each feature
// is a separate stage starting from the base image, enabling better layer caching.
// If a feature has dependencies, it copies from the dependent feature stages.
func buildMultiStageDockerfile(containerUser, remoteUser, baseImage string, features []*config.FeatureSet, featureFolder string) string {
	var stages []string
	var copyFeatures []string

	// Generate a map of feature index by normalized ID for dependency resolution
	featureIndexMap := make(map[string]int)
	for i, f := range features {
		featureIndexMap[normalizeFeatureID(f.ConfigID)] = i
	}

	// Generate a stage for each feature
	for i, feature := range features {
		stageName := getFeatureStageName(i)

		// Determine which stages this feature depends on
		deps := getFeatureDependencies(feature, features, featureIndexMap)

		// Build the feature stage
		stage := buildFeatureStage(i, feature, featureFolder, baseImage, deps)
		stages = append(stages, stage)

		// Add to integration stage copy list
		copyFeatures = append(copyFeatures, fmt.Sprintf("COPY --from=%s / /", stageName))
	}

	// Build the integration stage
	integrationStage := buildIntegrationStage(containerUser, baseImage, copyFeatures)
	stages = append(stages, integrationStage)

	return strings.Join(stages, "\n\n")
}

// getFeatureStageName returns the stage name for a feature at given index
func getFeatureStageName(index int) string {
	return fmt.Sprintf("feature-%d", index)
}

// getFeatureDependencies returns the indices of features that the given feature depends on
func getFeatureDependencies(feature *config.FeatureSet, features []*config.FeatureSet, featureIndexMap map[string]int) []int {
	var deps []int

	// Check hard dependencies (dependsOn)
	for depID := range feature.Config.DependsOn {
		if depIndex, ok := featureIndexMap[normalizeFeatureID(depID)]; ok {
			deps = append(deps, depIndex)
		}
	}

	return deps
}

// buildFeatureStage generates a Dockerfile stage for a single feature
func buildFeatureStage(index int, feature *config.FeatureSet, featureFolder, baseImage string, deps []int) string {
	stageName := getFeatureStageName(index)

	var sb strings.Builder

	// Start with FROM base
	sb.WriteString(fmt.Sprintf("FROM %s AS %s\n", baseImage, stageName))

	// If there are dependencies, copy from them first
	if len(deps) > 0 {
		for _, depIdx := range deps {
			sb.WriteString(fmt.Sprintf("COPY --from=%s / /\n", getFeatureStageName(depIdx)))
		}
	}

	// Copy this feature's files
	sb.WriteString(fmt.Sprintf("COPY ./%s/%d/ /tmp/build-features/%d/\n",
		config.DevPodContextFeatureFolder, index, index))
	sb.WriteString(fmt.Sprintf("COPY ./.devpod-internal/devcontainer-features.builtin.env /tmp/build-features/\n"))

	// Add environment variables from the feature
	for k, v := range feature.Config.ContainerEnv {
		sb.WriteString(fmt.Sprintf("ENV %s=%s\n", k, v))
	}

	// Run the feature install script
	sb.WriteString(fmt.Sprintf("RUN chmod -R 0755 /tmp/build-features/%d && "+
		"cd /tmp/build-features/%d && "+
		"chmod +x ./devcontainer-features-install.sh && "+
		"./devcontainer-features-install.sh\n", index, index))

	return sb.String()
}

// buildIntegrationStage generates the final integration stage that combines all features
func buildIntegrationStage(containerUser, baseImage string, copyFeatures []string) string {
	var sb strings.Builder

	sb.WriteString(fmt.Sprintf("FROM %s AS dev_containers_target_stage\n", baseImage))
	sb.WriteString("USER root\n")

	// Copy from all feature stages
	for _, copyStmt := range copyFeatures {
		sb.WriteString(copyStmt + "\n")
	}

	// Write the builtin env with home directories
	sb.WriteString(fmt.Sprintf("RUN "+
		"echo \"_CONTAINER_USER_HOME=$(getent passwd %s | cut -d: -f6)\" >> /tmp/build-features/devcontainer-features.builtin.env && "+
		"echo \"_REMOTE_USER_HOME=$(getent passwd %s | cut -d: -f6)\" >> /tmp/build-features/devcontainer-features.builtin.env\n",
		containerUser, containerUser))

	sb.WriteString("ARG _DEV_CONTAINERS_IMAGE_USER=root\n")
	sb.WriteString("USER $_DEV_CONTAINERS_IMAGE_USER\n")

	return sb.String()
}

func generateContainerEnvs(feature *config.FeatureSet) string {
	result := []string{}
	if len(feature.Config.ContainerEnv) == 0 {
		return ""
	}

	for k, v := range feature.Config.ContainerEnv {
		result = append(result, fmt.Sprintf("ENV %s=%s", k, v))
	}
	return strings.Join(result, "\n")
}

func findContainerUsers(baseImageMetadata *config.ImageMetadataConfig, composeServiceUser, imageUser string) (string, string) {
	reversed := config.ReverseSlice(baseImageMetadata.Config)
	containerUser := ""
	remoteUser := ""
	for _, imageMetadata := range reversed {
		if containerUser == "" && imageMetadata.ContainerUser != "" {
			containerUser = imageMetadata.ContainerUser
		}
		if remoteUser == "" && imageMetadata.RemoteUser != "" {
			remoteUser = imageMetadata.RemoteUser
		}
	}

	if containerUser == "" {
		if composeServiceUser != "" {
			containerUser = composeServiceUser
		} else if imageUser != "" {
			containerUser = imageUser
		}
	}
	if remoteUser == "" {
		if composeServiceUser != "" {
			remoteUser = composeServiceUser
		} else if imageUser != "" {
			remoteUser = imageUser
		}
	}
	return containerUser, remoteUser
}

func fetchFeatures(devContainerConfig *config.DevContainerConfig, log log.Logger, forceBuild bool) ([]*config.FeatureSet, error) {
	processor := &featureProcessor{
		devContainerConfig: devContainerConfig,
		log:                log,
		forceBuild:         forceBuild,
	}

	userFeatures, err := getUserFeatures(processor, devContainerConfig)
	if err != nil {
		return nil, err
	}

	allFeatures, err := resolveDependencies(processor, userFeatures)
	if err != nil {
		return nil, fmt.Errorf("resolve dependencies: %w", err)
	}

	featureSets := make([]*config.FeatureSet, 0, len(allFeatures))
	for _, featureSet := range allFeatures {
		featureSets = append(featureSets, featureSet)
	}

	featureSets, err = getSortedFeatureSets(devContainerConfig, featureSets)
	if err != nil {
		return nil, fmt.Errorf("failed to get sorted feature sets: %w", err)
	}

	return featureSets, nil
}

func getUserFeatures(processor *featureProcessor, devContainerConfig *config.DevContainerConfig) (map[string]*config.FeatureSet, error) {
	userFeatures := map[string]*config.FeatureSet{}
	for featureID, featureOptions := range devContainerConfig.Features {
		featureSet, err := processor.processFeature(featureID, featureOptions)
		if err != nil {
			return nil, fmt.Errorf("process feature %s: %w", featureID, err)
		}
		userFeatures[featureSet.ConfigID] = featureSet
	}
	return userFeatures, nil
}

type featureProcessor struct {
	devContainerConfig *config.DevContainerConfig
	log                log.Logger
	forceBuild         bool
}

func (p *featureProcessor) processFeature(featureID string, featureOptions any) (*config.FeatureSet, error) {
	featureFolder, err := ProcessFeatureID(featureID, p.devContainerConfig, p.log, p.forceBuild)
	if err != nil {
		return nil, fmt.Errorf("process feature ID %s: %w", featureID, err)
	}

	p.log.Debugf("parse dev container feature in %s", featureFolder)
	featureConfig, err := config.ParseDevContainerFeature(featureFolder)
	if err != nil {
		return nil, fmt.Errorf("parse feature: %w", err)
	}

	return &config.FeatureSet{
		ConfigID: normalizeFeatureID(featureID),
		Folder:   featureFolder,
		Config:   featureConfig,
		Options:  featureOptions,
	}, nil
}

type featureDependencyResolver struct {
	features  map[string]*config.FeatureSet
	resolved  map[string]*config.FeatureSet
	visiting  map[string]bool
	processor *featureProcessor
}

func (r *featureDependencyResolver) resolveFeatureDependency(featureID string, featureSet *config.FeatureSet) error {
	if r.resolved[featureID] != nil {
		return nil // Already resolved
	}

	if r.visiting[featureID] {
		return fmt.Errorf("circular dependency detected involving feature %s", featureID)
	}

	r.visiting[featureID] = true
	defer func() { r.visiting[featureID] = false }()

	for depID, depOptions := range featureSet.Config.DependsOn {
		normalizedDepID := normalizeFeatureID(depID)
		depFeatureSet, exists := r.features[normalizedDepID]
		if !exists {
			r.processor.log.Debugf("installing dependency feature %s", depID)
			var err error
			depFeatureSet, err = r.processor.processFeature(depID, depOptions)
			if err != nil {
				return fmt.Errorf("failed to resolve dependency %s: %w", depID, err)
			}
			r.features[normalizedDepID] = depFeatureSet
		}

		err := r.resolveFeatureDependency(normalizedDepID, depFeatureSet)
		if err != nil {
			return err
		}
	}

	r.resolved[featureID] = featureSet
	return nil
}

func resolveDependencies(
	processor *featureProcessor,
	features map[string]*config.FeatureSet,
) (map[string]*config.FeatureSet, error) {
	resolver := &featureDependencyResolver{
		features:  features,
		resolved:  make(map[string]*config.FeatureSet),
		visiting:  make(map[string]bool),
		processor: processor,
	}

	for featureID, featureSet := range features {
		err := resolver.resolveFeatureDependency(featureID, featureSet)
		if err != nil {
			return nil, err
		}
	}

	return resolver.resolved, nil
}

func normalizeFeatureID(featureID string) string {
	ref, err := name.ParseReference(featureID)
	if err != nil {
		return featureID
	}

	tag, ok := ref.(name.Tag)
	if ok {
		return tag.Repository.Name()
	}

	return ref.String()
}

func getSortedFeatureSets(devContainer *config.DevContainerConfig, featureSets []*config.FeatureSet) ([]*config.FeatureSet, error) {
	orderedFeatureSets, err := getOrderedFeatureSets(featureSets)
	if err != nil {
		return nil, err
	}

	if len(devContainer.OverrideFeatureInstallOrder) == 0 {
		return orderedFeatureSets, nil
	}

	return sortFeaturesByOverride(devContainer.OverrideFeatureInstallOrder, orderedFeatureSets), nil
}

func sortFeaturesByOverride(overrideOrder []string, featureSets []*config.FeatureSet) []*config.FeatureSet {
	orderedFeatures := make([]*config.FeatureSet, 0, len(featureSets))
	seen := make(map[string]bool)

	for _, overrideFeatureID := range overrideOrder {
		feature := extractFeatureByID(featureSets, overrideFeatureID)
		if feature == nil {
			normalizedID := normalizeFeatureID(overrideFeatureID)
			feature = extractFeatureByID(featureSets, normalizedID)
		}

		if feature != nil && !seen[feature.ConfigID] {
			orderedFeatures = append(orderedFeatures, feature)
			seen[feature.ConfigID] = true
		}
	}

	for _, feature := range featureSets {
		if !seen[feature.ConfigID] {
			orderedFeatures = append(orderedFeatures, feature)
			seen[feature.ConfigID] = true
		}
	}

	return orderedFeatures
}

func extractFeatureByID(features []*config.FeatureSet, featureID string) *config.FeatureSet {
	for _, feature := range features {
		if feature.ConfigID == featureID {
			return feature
		}
	}
	return nil
}

func containsFeature(features []*config.FeatureSet, featureID string) bool {
	for _, feature := range features {
		if feature.ConfigID == featureID {
			return true
		}
	}
	return false
}

func getOrderedFeatureSets(features []*config.FeatureSet) ([]*config.FeatureSet, error) {
	dependencyGraph, err := buildFeatureDependencyGraph(features)
	if err != nil {
		return nil, err
	}

	return dependencyGraph.Sort()
}

func buildFeatureDependencyGraph(features []*config.FeatureSet) (*graph.Graph[*config.FeatureSet], error) {
	g := graph.NewGraph[*config.FeatureSet]()
	featureLookup := buildFeatureLookupMap(features)
	if err := g.AddNodes(featureLookup); err != nil {
		return nil, fmt.Errorf("failed to add features: %w", err)
	}

	for _, feature := range features {
		if err := addHardDependencies(g, feature, featureLookup); err != nil {
			return nil, err
		}

		if err := addSoftDependencies(g, feature, featureLookup); err != nil {
			return nil, err
		}
	}

	return g, nil
}

func addHardDependencies(g *graph.Graph[*config.FeatureSet], feature *config.FeatureSet, featureLookup map[string]*config.FeatureSet) error {
	for id := range feature.Config.DependsOn {
		normalizedID := normalizeFeatureID(id)
		if _, exists := featureLookup[normalizedID]; exists {
			if err := g.AddEdge(normalizedID, feature.ConfigID); err != nil {
				return err
			}
		}
	}
	return nil
}

func addSoftDependencies(g *graph.Graph[*config.FeatureSet], feature *config.FeatureSet, featureLookup map[string]*config.FeatureSet) error {
	for _, id := range feature.Config.InstallsAfter {
		normalizedID := normalizeFeatureID(id)
		if _, exists := featureLookup[normalizedID]; !exists {
			continue
		}

		if hasHardDependency(feature, id, normalizedID) {
			continue // already added as hard dependency
		}

		if err := g.AddEdge(normalizedID, feature.ConfigID); err != nil {
			return err
		}
	}
	return nil
}

func buildFeatureLookupMap(features []*config.FeatureSet) map[string]*config.FeatureSet {
	lookup := make(map[string]*config.FeatureSet, len(features))
	for _, feature := range features {
		lookup[feature.ConfigID] = feature
	}
	return lookup
}

func hasHardDependency(feature *config.FeatureSet, originalID, normalizedID string) bool {
	if _, ok := feature.Config.DependsOn[originalID]; ok {
		return true
	}
	if _, ok := feature.Config.DependsOn[normalizedID]; ok {
		return true
	}
	for id := range feature.Config.DependsOn {
		if normalizeFeatureID(id) == normalizedID {
			return true
		}
	}
	return false
}

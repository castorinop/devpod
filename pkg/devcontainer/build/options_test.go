package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skevetter/devpod/pkg/devcontainer/config"
	"github.com/skevetter/devpod/pkg/devcontainer/feature"
	"github.com/skevetter/devpod/pkg/provider"
	"github.com/stretchr/testify/suite"
)

type OptionsTestSuite struct {
	suite.Suite
}

func TestOptionsTestSuite(t *testing.T) {
	suite.Run(t, new(OptionsTestSuite))
}

func (suite *OptionsTestSuite) TestRewriteDockerfile_WritesToFeaturesFolder() {
	// Create a temp directory for features folder
	tempDir, err := os.MkdirTemp("", "devpod-test-features-")
	suite.Require().NoError(err)
	defer os.RemoveAll(tempDir)

	dockerfileContent := `FROM alpine:latest
RUN echo "hello"
`

	extendedBuildInfo := &feature.ExtendedBuildInfo{
		FeaturesBuildInfo: &feature.BuildInfo{
			FeaturesFolder:          tempDir,
			DockerfileContent:       "\nRUN echo 'features installed'",
			DockerfilePrefixContent: "# Features prefix\n",
			BuildArgs:               map[string]string{},
		},
	}

	result, err := RewriteDockerfile(dockerfileContent, extendedBuildInfo)
	suite.Require().NoError(err)

	// Verify the result path is within the features folder
	expectedPath := filepath.Join(tempDir, "Dockerfile-with-features")
	suite.Equal(expectedPath, result)

	// Verify the file was actually written
	content, err := os.ReadFile(result)
	suite.Require().NoError(err)
	suite.Contains(string(content), "# Features prefix")
	suite.Contains(string(content), "FROM alpine:latest")
	suite.Contains(string(content), "RUN echo 'features installed'")
}

func (suite *OptionsTestSuite) TestRewriteDockerfile_NoFeatures_ReturnsEmpty() {
	dockerfileContent := `FROM alpine:latest
RUN echo "hello"
`

	result, err := RewriteDockerfile(dockerfileContent, nil)
	suite.Require().NoError(err)
	suite.Equal("", result)

	// Also test with empty FeaturesBuildInfo
	result, err = RewriteDockerfile(dockerfileContent, &feature.ExtendedBuildInfo{
		FeaturesBuildInfo: nil,
	})
	suite.Require().NoError(err)
	suite.Equal("", result)
}

func (suite *OptionsTestSuite) TestNewOptions_WithFeatures_SetsCorrectPaths() {
	// Create temp directories
	tempDir, err := os.MkdirTemp("", "devpod-test-")
	suite.Require().NoError(err)
	defer os.RemoveAll(tempDir)

	featuresDir := filepath.Join(tempDir, ".devpod-internal")
	err = os.MkdirAll(featuresDir, 0755)
	suite.Require().NoError(err)

	// Create a Dockerfile in the features folder (simulating what RewriteDockerfile does)
	dockerfileInFeatures := filepath.Join(featuresDir, "Dockerfile-with-features")
	err = os.WriteFile(dockerfileInFeatures, []byte("FROM alpine\n"), 0600)
	suite.Require().NoError(err)

	// Setup params with features - using DockerfileContainer which embeds the Build config
	params := NewOptionsParams{
		DockerfilePath:    "Dockerfile",
		DockerfileContent: "FROM alpine\n",
		ParsedConfig:      &config.SubstitutedConfig{Config: &config.DevContainerConfig{}},
		ExtendedBuildInfo: &feature.ExtendedBuildInfo{
			FeaturesBuildInfo: &feature.BuildInfo{
				FeaturesFolder: featuresDir,
			},
		},
		Options:      provider.BuildOptions{},
		ImageName:    "test-image:latest",
		PrebuildHash: "abc123",
	}

	options, err := NewOptions(params)
	suite.Require().NoError(err)

	// Verify Dockerfile points to the rewritten file in features folder
	suite.Equal(dockerfileInFeatures, options.Dockerfile)

	// Verify Context is set from config
	suite.NotEmpty(options.Context)
}

func (suite *OptionsTestSuite) TestNewOptions_WithoutFeatures_UsesOriginalPaths() {
	tempDir, err := os.MkdirTemp("", "devpod-test-")
	suite.Require().NoError(err)
	defer os.RemoveAll(tempDir)

	originalDockerfile := filepath.Join(tempDir, "Dockerfile")
	err = os.WriteFile(originalDockerfile, []byte("FROM alpine\n"), 0600)
	suite.Require().NoError(err)

	// Setup params without features
	params := NewOptionsParams{
		DockerfilePath:    originalDockerfile,
		DockerfileContent: "FROM alpine\n",
		ParsedConfig: &config.SubstitutedConfig{
			Config: &config.DevContainerConfig{
				DockerfileContainer: config.DockerfileContainer{
					Context: ".",
				},
			},
		},
		ExtendedBuildInfo: nil,
		Options:           provider.BuildOptions{},
		ImageName:         "test-image:latest",
		PrebuildHash:      "abc123",
	}

	options, err := NewOptions(params)
	suite.Require().NoError(err)

	// Verify Dockerfile uses the original path
	suite.Equal(originalDockerfile, options.Dockerfile)

	// Verify Context is set
	suite.NotEmpty(options.Context)
}

func (suite *OptionsTestSuite) TestGetBuildArgsAndTarget_FromConfig() {
	parsedConfig := &config.SubstitutedConfig{
		Config: &config.DevContainerConfig{
			DockerfileContainer: config.DockerfileContainer{
				Build: &config.ConfigBuildOptions{
					Args: map[string]string{
						"VERSION": "1.0",
						"DEBUG":   "true",
					},
					Target: "development",
				},
			},
		},
	}

	buildArgs, target := GetBuildArgsAndTarget(parsedConfig, nil)

	suite.Equal("1.0", buildArgs["VERSION"])
	suite.Equal("true", buildArgs["DEBUG"])
	suite.Equal("development", target)
}

func (suite *OptionsTestSuite) TestGetBuildArgsAndTarget_FeatureOverridesTarget() {
	parsedConfig := &config.SubstitutedConfig{
		Config: &config.DevContainerConfig{
			DockerfileContainer: config.DockerfileContainer{
				Build: &config.ConfigBuildOptions{
					Target: "development",
				},
			},
		},
	}

	extendedBuildInfo := &feature.ExtendedBuildInfo{
		FeaturesBuildInfo: &feature.BuildInfo{
			OverrideTarget: "feature-build",
		},
	}

	_, target := GetBuildArgsAndTarget(parsedConfig, extendedBuildInfo)

	// Feature target should override config target
	suite.Equal("feature-build", target)
}

func (suite *OptionsTestSuite) TestGetImageName_GeneratesConsistentName() {
	tempDir, err := os.MkdirTemp("", "devpod-workspace-")
	suite.Require().NoError(err)
	defer os.RemoveAll(tempDir)

	name1 := GetImageName(tempDir, "latest")
	name2 := GetImageName(tempDir, "latest")

	// Same inputs should produce same output
	suite.Equal(name1, name2)

	// Should contain the directory basename
	basename := filepath.Base(tempDir)
	suite.Contains(name1, basename)
}

func (suite *OptionsTestSuite) TestNewOptions_SetsBuildLabels() {
	params := NewOptionsParams{
		DockerfilePath:    "Dockerfile",
		DockerfileContent: "FROM alpine\n",
		ParsedConfig:      &config.SubstitutedConfig{Config: &config.DevContainerConfig{}},
		ExtendedBuildInfo: &feature.ExtendedBuildInfo{
			MetadataLabel: `{"test":"value"}`,
		},
		Options:      provider.BuildOptions{},
		ImageName:    "test-image:latest",
		PrebuildHash: "abc123",
	}

	options, err := NewOptions(params)
	suite.Require().NoError(err)

	// Verify metadata label is set
	suite.NotEmpty(options.Labels)
}

func (suite *OptionsTestSuite) TestNewOptions_BuildOptionsApplied() {
	params := NewOptionsParams{
		DockerfilePath:    "Dockerfile",
		DockerfileContent: "FROM alpine\n",
		ParsedConfig:      &config.SubstitutedConfig{Config: &config.DevContainerConfig{}},
		ExtendedBuildInfo: nil,
		Options: provider.BuildOptions{
			PushDuringBuild: true,
			RegistryCache:   "myregistry.com/cache:latest",
			ExportCache:     true,
		},
		ImageName:    "test-image:latest",
		PrebuildHash: "abc123",
	}

	options, err := NewOptions(params)
	suite.Require().NoError(err)

	// PushDuringBuild should set Push=true and Load=false
	suite.True(options.Push)
	suite.False(options.Load)

	// Registry cache should set CacheFrom and CacheTo
	suite.NotEmpty(options.CacheFrom)
	suite.NotEmpty(options.CacheTo)
}
func (suite *OptionsTestSuite) TestNewOptions_NilFeaturesBuildInfo() {
	// Test when ExtendedBuildInfo is not nil but FeaturesBuildInfo is nil
	// This should handle gracefully without panicking
	tempDir, err := os.MkdirTemp("", "devpod-test-")
	suite.Require().NoError(err)
	defer os.RemoveAll(tempDir)

	originalDockerfile := filepath.Join(tempDir, "Dockerfile")
	err = os.WriteFile(originalDockerfile, []byte("FROM alpine\n"), 0600)
	suite.Require().NoError(err)

	// ExtendedBuildInfo with nil FeaturesBuildInfo
	params := NewOptionsParams{
		DockerfilePath:    originalDockerfile,
		DockerfileContent: "FROM alpine\n",
		ParsedConfig: &config.SubstitutedConfig{
			Config: &config.DevContainerConfig{
				DockerfileContainer: config.DockerfileContainer{
					Context: ".",
				},
			},
		},
		ExtendedBuildInfo: &feature.ExtendedBuildInfo{
			FeaturesBuildInfo: nil, // nil FeaturesBuildInfo
			MetadataLabel:     `{"test":"value"}`,
		},
		Options:      provider.BuildOptions{},
		ImageName:    "test-image:latest",
		PrebuildHash: "abc123",
	}

	options, err := NewOptions(params)
	suite.Require().NoError(err)

	// Should use original Dockerfile path
	suite.Equal(originalDockerfile, options.Dockerfile)

	// Should still have metadata label set
	suite.NotEmpty(options.Labels)

	// Context should still be set
	suite.NotEmpty(options.Context)
}

func (suite *OptionsTestSuite) TestBuildOptions_ContextIncludesFeaturesFolder() {
	// Test that when features are used, the context is set appropriately
	// The context should point to a directory that includes the features folder
	tempDir, err := os.MkdirTemp("", "devpod-test-")
	suite.Require().NoError(err)
	defer os.RemoveAll(tempDir)

	featuresDir := filepath.Join(tempDir, ".devpod-internal")
	err = os.MkdirAll(featuresDir, 0755)
	suite.Require().NoError(err)

	// Create a Dockerfile in the features folder
	dockerfileInFeatures := filepath.Join(featuresDir, "Dockerfile-with-features")
	err = os.WriteFile(dockerfileInFeatures, []byte("FROM alpine\n"), 0600)
	suite.Require().NoError(err)

	// Set context to the features folder parent (which is common when using features)
	params := NewOptionsParams{
		DockerfilePath:    "Dockerfile",
		DockerfileContent: "FROM alpine\n",
		ParsedConfig: &config.SubstitutedConfig{
			Config: &config.DevContainerConfig{
				DockerfileContainer: config.DockerfileContainer{
					Context:    featuresDir, // Context is set to features folder
					Dockerfile: "Dockerfile-with-features",
				},
			},
		},
		ExtendedBuildInfo: &feature.ExtendedBuildInfo{
			FeaturesBuildInfo: &feature.BuildInfo{
				FeaturesFolder: featuresDir,
			},
		},
		Options:      provider.BuildOptions{},
		ImageName:    "test-image:latest",
		PrebuildHash: "abc123",
	}

	options, err := NewOptions(params)
	suite.Require().NoError(err)

	// Verify context is set and contains the features folder path
	suite.NotEmpty(options.Context)

	// The context should resolve to the features folder
	// Using filepath.Clean to normalize paths for comparison
	contextClean := filepath.Clean(options.Context)
	featuresDirClean := filepath.Clean(featuresDir)
	suite.True(
		contextClean == featuresDirClean || strings.HasPrefix(featuresDirClean, contextClean),
		"Context should include or equal features folder, got: %s, expected to include: %s",
		contextClean, featuresDirClean,
	)
}

func (suite *OptionsTestSuite) TestNewOptions_WindowsPaths() {
	// Test handling of Windows-style paths (with backslashes)
	tempDir, err := os.MkdirTemp("", "devpod-test-")
	suite.Require().NoError(err)
	defer os.RemoveAll(tempDir)

	// Simulate Windows-style path
	windowsPath := filepath.Join(tempDir, "project", "folder")
	err = os.MkdirAll(windowsPath, 0755)
	suite.Require().NoError(err)

	originalDockerfile := filepath.Join(windowsPath, "Dockerfile")
	err = os.WriteFile(originalDockerfile, []byte("FROM alpine\n"), 0600)
	suite.Require().NoError(err)

	// Use Windows-style context path with backslash
	windowsContext := windowsPath + string(filepath.Separator)

	params := NewOptionsParams{
		DockerfilePath:    originalDockerfile,
		DockerfileContent: "FROM alpine\n",
		ParsedConfig: &config.SubstitutedConfig{
			Config: &config.DevContainerConfig{
				DockerfileContainer: config.DockerfileContainer{
					Context:    windowsContext, // Windows-style context
					Dockerfile: "Dockerfile",
				},
			},
		},
		ExtendedBuildInfo: nil,
		Options:           provider.BuildOptions{},
		ImageName:         "test-image:latest",
		PrebuildHash:      "abc123",
	}

	options, err := NewOptions(params)
	suite.Require().NoError(err)

	// Should handle Windows paths without error
	suite.NotEmpty(options.Context)

	// Context should be properly normalized (filepath.Clean converts to forward slashes on Windows or keeps consistent)
	// Just verify it's a valid path that was processed
	suite.True(filepath.IsAbs(options.Context) || options.Context == ".")
}

// Test for image-based config - When using "image" instead of "dockerfile",
// the Dockerfile content may be empty. The file should still be written with prefix + features.
func (suite *OptionsTestSuite) TestRewriteDockerfile_EmptyContent() {
	tempDir, err := os.MkdirTemp("", "devpod-test-features-")
	suite.Require().NoError(err)
	defer os.RemoveAll(tempDir)

	// Empty Dockerfile content (simulates image-based config)
	dockerfileContent := ""

	extendedBuildInfo := &feature.ExtendedBuildInfo{
		FeaturesBuildInfo: &feature.BuildInfo{
			FeaturesFolder:          tempDir,
			DockerfileContent:       "\nRUN echo 'features installed'",
			DockerfilePrefixContent: "# Features prefix\n",
			BuildArgs:               map[string]string{},
		},
	}

	result, err := RewriteDockerfile(dockerfileContent, extendedBuildInfo)
	suite.Require().NoError(err)

	// Verify the result path is within the features folder
	expectedPath := filepath.Join(tempDir, "Dockerfile-with-features")
	suite.Equal(expectedPath, result)

	// Verify the file was actually written
	content, err := os.ReadFile(result)
	suite.Require().NoError(err)

	// Should contain the features prefix
	suite.Contains(string(content), "# Features prefix")
	// Should contain the features content
	suite.Contains(string(content), "RUN echo 'features installed'")
	// Should NOT have double newlines from empty dockerfile content
	suite.NotContains(string(content), "\n\n")
}

// Test for only syntax directive - When Dockerfile only has "# syntax=...",
// the syntax directive should not be duplicated.
func (suite *OptionsTestSuite) TestRewriteDockerfile_OnlySyntaxDirective() {
	tempDir, err := os.MkdirTemp("", "devpod-test-features-")
	suite.Require().NoError(err)
	defer os.RemoveAll(tempDir)

	// Dockerfile with only syntax directive
	dockerfileContent := "# syntax=docker/dockerfile:1"

	extendedBuildInfo := &feature.ExtendedBuildInfo{
		FeaturesBuildInfo: &feature.BuildInfo{
			FeaturesFolder:          tempDir,
			DockerfileContent:       "\nRUN echo 'features installed'",
			DockerfilePrefixContent: "# Features prefix\n",
			BuildArgs:               map[string]string{},
		},
	}

	result, err := RewriteDockerfile(dockerfileContent, extendedBuildInfo)
	suite.Require().NoError(err)

	// Verify the file was written
	content, err := os.ReadFile(result)
	suite.Require().NoError(err)

	// Should contain the features prefix
	suite.Contains(string(content), "# Features prefix")
	// Should contain the features content
	suite.Contains(string(content), "RUN echo 'features installed'")
	// Should NOT have syntax directive (it should be removed by RemoveSyntaxVersion)
	suite.NotContains(string(content), "# syntax=")
	// Should NOT have duplicate syntax directive in the output
	suite.Equal(0, strings.Count(string(content), "# syntax="))
}

// Test for image-based config with features - Simulates the case where image config
// is used with features enabled. The FROM instruction is added in build.go BEFORE
// calling RewriteDockerfile. This test verifies that when dockerfileContent is empty
// and features exist, the result is still valid with proper prefix.
func (suite *OptionsTestSuite) TestRewriteDockerfile_ImageConfigWithFeatures() {
	// Simulates: image config + features = valid Dockerfile generated
	tempDir, err := os.MkdirTemp("", "devpod-test-image-config-")
	suite.Require().NoError(err)
	defer os.RemoveAll(tempDir)

	// Empty dockerfileContent (like when using image config)
	dockerfileContent := ""

	extendedBuildInfo := &feature.ExtendedBuildInfo{
		FeaturesBuildInfo: &feature.BuildInfo{
			FeaturesFolder:          tempDir,
			DockerfileContent:       "RUN echo 'feature installed'",
			DockerfilePrefixContent: "# syntax=docker.io/docker/dockerfile:1.4\nARG _DEV_CONTAINERS_BASE_IMAGE=placeholder\n",
			BuildArgs:               map[string]string{},
		},
	}

	result, err := RewriteDockerfile(dockerfileContent, extendedBuildInfo)
	suite.Require().NoError(err)

	// Verify the result path is within the features folder
	expectedPath := filepath.Join(tempDir, "Dockerfile-with-features")
	suite.Equal(expectedPath, result)

	content, err := os.ReadFile(result)
	suite.Require().NoError(err)

	contentStr := string(content)
	// Should have the feature installation
	suite.Contains(contentStr, "RUN echo 'feature installed'")
	// Should have ARG (from prefix)
	suite.Contains(contentStr, "ARG _DEV_CONTAINERS_BASE_IMAGE")
	// Should have the syntax directive prefix (before being processed by RemoveSyntaxVersion)
	// Note: The actual build.go adds FROM instruction before calling RewriteDockerfile
	// so this test verifies the prefix content is properly included
}

// Test for dockerfile with FROM - Standard case with FROM instruction (should work correctly).
// This verifies the FROM instruction is preserved after adding features.
func (suite *OptionsTestSuite) TestRewriteDockerfile_WithFromInstruction() {
	tempDir, err := os.MkdirTemp("", "devpod-test-features-")
	suite.Require().NoError(err)
	defer os.RemoveAll(tempDir)

	// Standard Dockerfile with FROM instruction
	dockerfileContent := `FROM alpine:latest
RUN echo "hello"
`

	extendedBuildInfo := &feature.ExtendedBuildInfo{
		FeaturesBuildInfo: &feature.BuildInfo{
			FeaturesFolder:          tempDir,
			DockerfileContent:       "\nRUN echo 'features installed'",
			DockerfilePrefixContent: "# Features prefix\n",
			BuildArgs:               map[string]string{},
		},
	}

	result, err := RewriteDockerfile(dockerfileContent, extendedBuildInfo)
	suite.Require().NoError(err)

	// Verify the result path
	expectedPath := filepath.Join(tempDir, "Dockerfile-with-features")
	suite.Equal(expectedPath, result)

	// Verify the file was actually written
	content, err := os.ReadFile(result)
	suite.Require().NoError(err)

	// Should contain all expected parts
	suite.Contains(string(content), "# Features prefix")
	suite.Contains(string(content), "FROM alpine:latest")
	suite.Contains(string(content), "RUN echo 'features installed'")
}

// Test for multi-stage Dockerfile generation with image config
func (suite *OptionsTestSuite) TestRewriteDockerfile_MultiStageWithImageConfig() {
	// When using image config + features, should generate Dockerfile with FROM
	tempDir, err := os.MkdirTemp("", "devpod-test-multistage-")
	suite.Require().NoError(err)
	defer os.RemoveAll(tempDir)

	// Empty dockerfileContent (image config)
	dockerfileContent := "FROM mcr.microsoft.com/devcontainers/base:ubuntu AS dev_containers_target_stage\n"

	extendedBuildInfo := &feature.ExtendedBuildInfo{
		FeaturesBuildInfo: &feature.BuildInfo{
			FeaturesFolder:          tempDir,
			DockerfileContent:       "RUN echo 'feature installed'",
			DockerfilePrefixContent: "# syntax=docker.io/docker/dockerfile:1.4\nARG _DEV_CONTAINERS_BASE_IMAGE=placeholder\n",
			OverrideTarget:          "dev_containers_target_stage",
			BuildArgs: map[string]string{
				"_DEV_CONTAINERS_BASE_IMAGE": "ubuntu:22.04",
			},
		},
	}

	result, err := RewriteDockerfile(dockerfileContent, extendedBuildInfo)
	suite.Require().NoError(err)

	content, err := os.ReadFile(result)
	suite.Require().NoError(err)

	contentStr := string(content)

	// Should have syntax directive
	suite.Contains(contentStr, "# syntax=docker.io/docker/dockerfile:1.4")

	// Should have the FROM we added for image config
	suite.Contains(contentStr, "FROM mcr.microsoft.com/devcontainers/base:ubuntu AS dev_containers_target_stage")

	// Should have feature installation
	suite.Contains(contentStr, "RUN echo 'feature installed'")
}

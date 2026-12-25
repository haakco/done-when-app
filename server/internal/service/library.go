package service

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/haakco/done-when-app/server/internal/model"
)

type sectionAccumulator struct {
	durationSum   int64
	durationCount int
	sectionSums   map[string]int64
	sectionCounts map[string]int
}

func newSectionAccumulator() *sectionAccumulator {
	return &sectionAccumulator{
		sectionSums:   map[string]int64{},
		sectionCounts: map[string]int{},
	}
}

func (a *sectionAccumulator) add(summary *model.FinishSummary) {
	if summary == nil {
		return
	}
	a.durationSum += summary.ActualDurationSeconds
	a.durationCount++
	for slug, secs := range summary.SectionElapsedSeconds {
		a.sectionSums[slug] += secs
		a.sectionCounts[slug]++
	}
}

// GetLibrary groups runs into Current / Unfinished / Completed and computes section averages.
func (s *Service) GetLibrary(ctx context.Context, owner model.Owner, page model.PageParams) (model.LibraryView, error) {
	if !isValidOwner(owner) {
		return model.LibraryView{}, fmt.Errorf("%w: invalid owner", model.ErrForbidden)
	}
	norm, err := normalizePageParams(page)
	if err != nil {
		return model.LibraryView{}, err
	}
	data, err := s.repo.LoadLibraryData(ctx, owner, norm)
	if err != nil {
		return model.LibraryView{}, err
	}
	view := model.LibraryView{
		LatestRunID: data.LatestRunID,
		Unfinished:  []model.RunSummary{},
		Completed:   []model.RunSummary{},
		Types:       []model.LibraryTypeSummary{},
		Limit:       norm.Limit,
		Offset:      norm.Offset,
		ServerTime:  s.ServerTime(),
	}
	if data.CurrentRun != nil {
		summary := summarizeRun(*data.CurrentRun)
		view.Current = &summary
	}
	typeMap, accMap := initLibraryTypes(data.Types)
	groupRuns(&view, data.Runs, data.LatestRunID, typeMap, accMap, norm)
	view.Types = finalizeLibraryTypes(typeMap, accMap)
	return view, nil
}

func initLibraryTypes(types []model.MeetingType) (map[string]*model.LibraryTypeSummary, map[string]*sectionAccumulator) {
	typeMap := make(map[string]*model.LibraryTypeSummary, len(types))
	accMap := make(map[string]*sectionAccumulator, len(types))
	for _, mt := range types {
		typeMap[mt.ID] = &model.LibraryTypeSummary{
			ID:                           mt.ID,
			Title:                        mt.Title,
			Version:                      mt.Version,
			ContentHash:                  mt.ContentHash,
			Deleted:                      mt.DeletedAt != nil,
			AverageSectionElapsedSeconds: map[string]float64{},
		}
		accMap[mt.ID] = newSectionAccumulator()
	}
	return typeMap, accMap
}

func groupRuns(
	view *model.LibraryView,
	runs []model.MeetingRun,
	latestRunID *string,
	typeMap map[string]*model.LibraryTypeSummary,
	accMap map[string]*sectionAccumulator,
	page model.PageParams,
) {
	for _, run := range runs {
		summary := summarizeRun(run)
		if view.Current == nil && latestRunID != nil && run.ID == *latestRunID {
			copied := summary
			view.Current = &copied
		}
		entry := lookupOrInitLibraryType(typeMap, accMap, run.TemplateID, page)
		if entry != nil {
			entry.RunCount++
		}
		if run.CompletedAt == nil {
			view.Unfinished = append(view.Unfinished, summary)
			if entry != nil {
				entry.UnfinishedCount++
			}
			continue
		}
		view.Completed = append(view.Completed, summary)
		if entry != nil {
			entry.CompletedCount++
			accMap[run.TemplateID].add(run.FinishSummary)
		}
	}
	slices.SortFunc(view.Unfinished, func(a, b model.RunSummary) int {
		return b.StartedAt.Compare(a.StartedAt)
	})
	slices.SortFunc(view.Completed, func(a, b model.RunSummary) int {
		return b.CompletedAt.Compare(*a.CompletedAt)
	})
}

func lookupOrInitLibraryType(
	typeMap map[string]*model.LibraryTypeSummary,
	accMap map[string]*sectionAccumulator,
	templateID string,
	page model.PageParams,
) *model.LibraryTypeSummary {
	if existing, ok := typeMap[templateID]; ok {
		return existing
	}
	if page.Offset > 0 || len(typeMap) >= page.Limit {
		return nil
	}
	entry := &model.LibraryTypeSummary{
		ID:                           templateID,
		Title:                        templateID,
		Deleted:                      true,
		AverageSectionElapsedSeconds: map[string]float64{},
	}
	typeMap[templateID] = entry
	accMap[templateID] = newSectionAccumulator()
	return entry
}

func finalizeLibraryTypes(
	typeMap map[string]*model.LibraryTypeSummary,
	accMap map[string]*sectionAccumulator,
) []model.LibraryTypeSummary {
	out := make([]model.LibraryTypeSummary, 0, len(typeMap))
	for id, entry := range typeMap {
		if entry.Deleted && entry.RunCount == 0 {
			continue
		}
		acc := accMap[id]
		if acc.durationCount > 0 {
			avg := float64(acc.durationSum) / float64(acc.durationCount)
			entry.AverageActualDurationSeconds = &avg
		}
		for slug, count := range acc.sectionCounts {
			entry.AverageSectionElapsedSeconds[slug] = float64(acc.sectionSums[slug]) / float64(count)
		}
		out = append(out, *entry)
	}
	slices.SortFunc(out, func(a, b model.LibraryTypeSummary) int {
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

func summarizeRun(run model.MeetingRun) model.RunSummary {
	return model.RunSummary{
		ID:              run.ID,
		TemplateID:      run.TemplateID,
		TemplateHash:    run.TemplateHash,
		StartedAt:       run.StartedAt,
		DurationMinutes: run.DurationMinutes,
		CompletedAt:     run.CompletedAt,
		ChangeSeq:       run.ChangeSeq,
		FinishSummary:   run.FinishSummary,
	}
}

module Page.Linear exposing (Model, Msg, init, reload, update, view)

import Api
import Dict
import Html exposing (Html, a, div, h1, label, li, option, select, span, text, ul)
import Html.Attributes exposing (attribute, class, for, href, id, selected, value)
import Html.Events exposing (onInput)
import Icon
import Set
import Shared exposing (Shared)
import Ui
import When


type alias Model =
    { result : Maybe (Result Api.Error { enabled : Bool, catalog : Maybe Api.LinearCatalog })
    , initiative : String
    , project : String
    , team : String
    , issueView : String
    }


type Msg
    = Loaded (Result Api.Error { enabled : Bool, catalog : Maybe Api.LinearCatalog })
    | Initiative String
    | Project String
    | Team String
    | IssueView String


init : ( Model, Cmd Msg )
init =
    ( { result = Nothing, initiative = "", project = "", team = "", issueView = "" }, reload )


reload : Cmd Msg
reload =
    Api.getLinear Loaded


update : Msg -> Model -> Model
update msg model =
    case msg of
        Loaded result ->
            { model | result = Just result }

        Initiative id ->
            { model | initiative = id, project = "" }

        Project id ->
            { model | project = id }

        Team id ->
            { model | team = id }

        IssueView choice ->
            { model | issueView = choice }


view : Shared -> Model -> { title : String, body : List (Html Msg) }
view shared model =
    { title = "Linear · fab"
    , body =
        [ div [ class "page-head" ] [ h1 [ class "page-title" ] [ text "Linear" ] ]
        , case model.result of
            Nothing ->
                div [ class "hint", attribute "role" "status" ] [ text "Loading Linear…" ]

            Just (Err e) ->
                Ui.errorBanner e.message

            Just (Ok result) ->
                case result.catalog of
                    Just data ->
                        work shared model data

                    Nothing ->
                        div [ class "hint", attribute "role" "status" ]
                            [ text
                                (if result.enabled then
                                    "Waiting for the first Linear sync."

                                 else
                                    "Configure a read-only Linear API key in Fab’s host configuration to sync this view."
                                )
                            ]
        ]
    }


work : Shared -> Model -> Api.LinearCatalog -> Html Msg
work shared model data =
    let
        hierarchy nodes =
            Dict.fromList (List.map (\n -> ( n.id, ( n.name, n.parent ) )) nodes)

        initiatives =
            hierarchy data.initiatives

        teams =
            hierarchy data.teams

        inInitiative project =
            model.initiative == "" || List.any (\id -> List.member model.initiative (branch initiatives id Set.empty)) project.initiatives

        projects =
            List.filter inInitiative data.projects |> List.sortBy .name

        projectIds =
            Set.fromList (List.map .id data.projects)

        matching i =
            (model.team == "" || List.member model.team (branch teams i.team Set.empty))
                && (model.project == "" || i.project == model.project)
                && (model.issueView == "" || (i.stateType == "backlog" && (model.issueView /= "unassigned" || i.assignee == Nothing)))

        grouped =
            List.filter matching data.issues
                |> List.foldr (\i -> Dict.update i.project (\xs -> Just (i :: Maybe.withDefault [] xs))) Dict.empty

        projectRows =
            List.filterMap
                (\p ->
                    let
                        names nodes ids =
                            List.map (hierarchyName nodes) ids |> List.filter ((/=) "") |> List.sort
                    in
                    Dict.get p.id grouped
                        |> Maybe.map (issueGroup p.name p.url (names initiatives p.initiatives ++ names teams p.teams))
                )
                projects

        other =
            if model.project == "" && model.initiative == "" then
                Dict.filter (\id _ -> not (Set.member id projectIds)) grouped |> Dict.values |> List.concat

            else
                []
    in
    div [ class "section linear-work" ]
        ([ div [ class "linear-filters" ]
            [ filter "Initiative" Initiative model.initiative (List.map (\i -> ( i.id, hierarchyName initiatives i.id )) data.initiatives)
            , filter "Project" Project model.project (List.map (\p -> ( p.id, p.name )) projects)
            , filter "Team" Team model.team (List.map (\t -> ( t.id, hierarchyName teams t.id ++ " (" ++ t.key ++ ")" )) data.teams)
            , filter "Issue view" IssueView model.issueView [ ( "backlog", "Backlog" ), ( "unassigned", "Unassigned backlog" ) ]
            ]
         , div [ class "hint" ] [ text ("Last synced " ++ When.local shared.clock.zone data.syncedAt) ]
         ]
            ++ projectRows
            ++ (if List.isEmpty other then [] else [ issueGroup "No visible project" "" [] other ])
            ++ (if List.isEmpty projectRows && List.isEmpty other then
                    [ div [ class "empty" ] [ text "No issues match these filters." ] ]

                else
                    []
               )
        )


branch : Dict.Dict String ( String, String ) -> String -> Set.Set String -> List String
branch nodes id seen =
    case Dict.get id nodes of
        Just ( _, parent ) ->
            if Set.member id seen then
                []

            else
                id :: branch nodes parent (Set.insert id seen)

        Nothing ->
            []


hierarchyName : Dict.Dict String ( String, String ) -> String -> String
hierarchyName nodes id =
    branch nodes id Set.empty
        |> List.reverse
        |> List.filterMap (\key -> Dict.get key nodes |> Maybe.map Tuple.first)
        |> String.join " / "


filter : String -> (String -> Msg) -> String -> List ( String, String ) -> Html Msg
filter name toMsg chosen options =
    let
        control =
            "linear-filter-" ++ String.toLower name
    in
    div [ class "field" ]
        [ label [ class "field-label", for control ] [ text name ]
        , select [ class "select", id control, onInput toMsg ]
            (List.map
                (\( key, caption ) -> option [ value key, selected (key == chosen) ] [ text caption ])
                (( "", "All" ) :: List.sortBy Tuple.second options)
            )
        ]


issueGroup : String -> String -> List String -> List Api.LinearIssue -> Html Msg
issueGroup name url scopes issues =
    Ui.section
        { icon = Icon.folder, title = name, count = Just (List.length issues)
        , aside = if url == "" then [] else [ a [ href url ] [ text "Open project in Linear" ] ]
        }
        [ Ui.when (not (List.isEmpty scopes)) (div [ class "hint" ] [ text (String.join " · " scopes) ])
        , ul [ class "card linear-issues" ] (List.map issueRow issues)
        ]


issueRow : Api.LinearIssue -> Html Msg
issueRow issue =
    li [ class "linear-issue" ]
        [ div [ class "linear-issue-title" ]
            [ a [ href issue.url ] [ text issue.identifier ]
            , text (" " ++ issue.title)
            ]
        , div [ class "row" ]
            [ span [ class "hint" ] [ text issue.state ]
            , Ui.when (issue.stateType == "backlog") (span [ class "hint" ] [ text (Maybe.withDefault "Unassigned" issue.assignee) ])
            , if issue.workstream /= "" then
                a [ class "btn btn-sm", href (Api.wsHref issue.workstream) ] [ text "View workstream" ]

              else
                case issue.ready of
                    Just task ->
                        a [ class "btn btn-sm", href (Api.startHref task) ] [ text "Start…" ]

                    Nothing ->
                        Ui.when (issue.note /= "") (a [ href (Api.readHref issue.note) ] [ text "View task" ])
            ]
        ]
